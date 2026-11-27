// Package service is the generator `spinup generate service <name> --lang rust|python|bun`
// (ADR 0022 §2, ADR 0039 section 12.10). It writes services/<name>/ and appends a [[services]]
// table to spinup.toml. `--lang node` fails with a Try line that names `--lang bun`.
//
// The lockfiles in templates/ are shared files (main loop only):
// templates/rust/Cargo.toml, templates/rust/Cargo.lock, templates/python/pyproject.toml,
// templates/python/uv.lock, templates/bun/package.json, and templates/bun/bun.lock.
// Their versions equal the crates, python_packages, and bun_packages pins in stackversions.yaml.
package service
