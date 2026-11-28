package migrate

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/stopyellingatme/spinup/internal/gen/resource/validation"
)

// ValidationKnownFieldsID identifies the generated JSON middleware codemod.
const ValidationKnownFieldsID = "0002_validation_known_fields"

func init() { Register(validationKnownFields(os.Stdout)) }

// bodyNullDesc is the change of a handler test that loses its stale "body null" case.
const bodyNullDesc = "Remove the body null case from the field-error table: a null body now gets 422 with no field errors"

// validationKnownFields returns codemod 0002. It writes one line to out for each handler
// test that it changes.
func validationKnownFields(out io.Writer) Migration {
	return Migration{
		ID: ValidationKnownFieldsID,
		// The commit count identifies the release that shipped this codemod.
		Since: "0.1.0-alpha.625",
		Desc:  "Limit and validate JSON bodies in generated resource routes",
		Stage: After,
		Plan: func(c *Ctx) ([]Change, error) {
			source, err := readValidation(c.Root)
			if err != nil || source == nil {
				return nil, err
			}
			_, changed, err := validation.Upgrade(source)
			if err != nil {
				return []Change{{Path: validation.Path, Desc: "Manual step: " + err.Error()}}, err
			}
			var changes []Change
			if changed {
				changes = append(changes, Change{Path: validation.Path, Desc: "Add knownFields and validate JSON bodies with a 1 MiB limit"})
			}
			tests, err := staleBodyNullTests(c.Root)
			if err != nil {
				return changes, err
			}
			for _, path := range tests {
				changes = append(changes, Change{Path: path, Desc: bodyNullDesc})
			}
			return changes, nil
		},
		Apply: func(c *Ctx) error {
			source, err := readValidation(c.Root)
			if err != nil || source == nil {
				return err
			}
			data, changed, err := validation.Upgrade(source)
			if err != nil {
				return err
			}
			if changed {
				if err := os.WriteFile(filepath.Join(c.Root, filepath.FromSlash(validation.Path)), data, 0o644); err != nil {
					return fmt.Errorf("write %s: %w\nTry: check the file permissions", validation.Path, err)
				}
			}
			// The new middleware answers a null body with no field errors, so the old
			// generated test case fails. Remove it from each resource test.
			tests, err := staleBodyNullTests(c.Root)
			if err != nil {
				return err
			}
			fixed, err := fixStaleBodyNullTests(c.Root, tests, c.Lock)
			for _, path := range fixed {
				_, _ = fmt.Fprintf(out, "Migration %s: %s: remove the stale body null case\n", ValidationKnownFieldsID, path)
			}
			return err
		},
	}
}

func readValidation(root string) ([]byte, error) {
	path := filepath.Join(root, filepath.FromSlash(validation.Path))
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check %s: %w\nTry: check the file permissions", validation.Path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("cannot migrate %s: the path is not a regular file\nTry: replace the path with a regular middleware file", validation.Path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w\nTry: check the file permissions", validation.Path, err)
	}
	return data, nil
}
