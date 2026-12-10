package newapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	run "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/ui"
	"github.com/stopyellingatme/spinup/internal/vfs"
	"github.com/stopyellingatme/spinup/internal/webtool"
)

// Apply writes the application, its local environment, and its lock.
// Git failures produce warnings and leave the generated application available.
func Apply(ctx context.Context, result *Result, o Options, runner run.Runner, printer *ui.Printer) error {
	for _, warning := range result.Warnings {
		printer.Warnf("%s", warning)
	}
	if result.KitReplace != "" {
		printer.Infof("Note: using local kit at %s", result.KitReplace)
	}
	if err := checkTarget(result.Dir); err != nil {
		return err
	}
	kept, err := checkPlanTarget(result.Dir, result.Plan)
	if err != nil {
		return err
	}
	if o.DryRun {
		if !o.JSON {
			for _, file := range result.Plan.Sorted().Files {
				printer.Printf("%s (%s)\n", file.Path, file.Class)
			}
			printer.Println("spinup.lock (CLI-owned)")
			printer.Println(".env (local)")
		}
	} else {
		if err := result.Lock.Validate(); err != nil {
			return err
		}
		if err := os.MkdirAll(result.Dir, 0755); err != nil {
			return creationError(err)
		}
		for _, path := range kept {
			if err := os.Rename(filepath.Join(result.Dir, path), filepath.Join(result.Dir, path+".orig")); err != nil {
				return creationError(err)
			}
			if o.JSON {
				printer.Warnf("kept %s as %s.orig", path, path)
			} else {
				printer.Printf("kept %s as %s.orig\n", path, path)
			}
		}
		if _, err := vfs.Apply(result.Dir, result.Plan, vfs.ApplyOptions{}); err != nil {
			return creationError(err)
		}
		if err := copyEnvironment(result.Dir); err != nil {
			return creationError(err)
		}
		if err := result.Lock.Save(filepath.Join(result.Dir, "spinup.lock")); err != nil {
			return err
		}
		_, gitErr := os.Lstat(filepath.Join(result.Dir, ".git"))
		if !o.NoGit && os.IsNotExist(gitErr) {
			initializeGit(ctx, result.Dir, o.Version, runner, printer)
		}
	}
	if o.JSON {
		return printer.JSON(struct {
			Dir   string   `json:"dir"`
			Packs []string `json:"packs"`
			Files int      `json:"files"`
		}{result.Dir, result.Packs, len(result.Plan.Files)})
	}
	if o.DryRun {
		return nil
	}
	printer.Printf("Created %s (%d files) from packs %s\n", o.Name, len(result.Plan.Files), strings.Join(result.Packs, ", "))
	printer.Printf("\nNext:\n  %s\n", strings.Join(nextSteps(result, o.Name), "\n  "))
	printDefaultURLs(printer, hasWebPack(result))
	return nil
}

func nextSteps(result *Result, name string) []string {
	steps := []string{"cd " + name, "spinup doctor"}
	if hasWebPack(result) {
		tool := webtool.FromLock(result.Lock)
		steps = append(steps, "cd web && "+tool.Install(false, false).String())
	}
	return append(steps, "spinup dev")
}

func hasWebPack(result *Result) bool {
	return slices.Contains(result.Packs, "web")
}

func printDefaultURLs(printer *ui.Printer, web bool) {
	if web {
		printer.Println("\nApp      http://localhost:5173")
	}
	printer.Println("API      http://localhost:8080")
	printer.Println("Mailpit  http://localhost:8025")
}

func copyEnvironment(root string) error {
	data, err := os.ReadFile(filepath.Join(root, ".env.example"))
	if err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(root, ".env"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func initializeGit(ctx context.Context, dir, version string, runner run.Runner, printer *ui.Printer) {
	if version == "" {
		version = "dev"
	}
	commands := [][]string{{"init", "-b", "main"}, {"add", "-A"}, {"commit", "-m", fmt.Sprintf("Initial commit from spinup %s", version)}}
	for _, args := range commands {
		if _, err := runner.Run(ctx, run.Cmd{Name: "git", Args: args, Dir: dir}); err != nil {
			printer.Warnf("Git initialization did not finish: %v. Try: configure git and commit the app manually.", err)
			return
		}
	}
}

// checkPlanTarget checks every path before the apply step changes the target.
func checkPlanTarget(root string, plan vfs.Plan) ([]string, error) {
	var kept []string
	for _, file := range plan.Sorted().Files {
		if file.Delete {
			continue
		}
		path := filepath.FromSlash(file.Path)
		for parent := filepath.Dir(path); parent != "."; parent = filepath.Dir(parent) {
			info, err := os.Lstat(filepath.Join(root, parent))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, creationError(err)
			}
			if !info.IsDir() {
				return nil, fmt.Errorf("cannot create %q: parent %q is not a directory\nTry: remove the conflicting path", file.Path, parent)
			}
		}
		info, err := os.Lstat(filepath.Join(root, path))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, creationError(err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("cannot create %q: the existing path is not a regular file\nTry: remove the conflicting path", file.Path)
		}
		_, err = os.Lstat(filepath.Join(root, path+".orig"))
		if err == nil {
			return nil, fmt.Errorf("cannot keep %q: %q already exists\nTry: move or remove the existing backup", file.Path, file.Path+".orig")
		}
		if !os.IsNotExist(err) {
			return nil, creationError(err)
		}
		kept = append(kept, file.Path)
	}
	return kept, nil
}
