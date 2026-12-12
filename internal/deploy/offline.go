package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	runexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/services"
	"github.com/stopyellingatme/spinup/internal/ui"
	"go.yaml.in/yaml/v3"
)

func offlineError(why string) error {
	return offlineProblem(why, "correct the preview inputs, then run spinup deploy --dry-run --offline --env <environment>.")
}

func offlineProblem(why, try string) error {
	return &ui.Error{What: "Cannot preview the deploy because " + why, Try: try}
}

func offlinePreview(ctx context.Context, o Options, d Deps) error {
	if !o.DryRun {
		return offlineProblem("--offline requires --dry-run", "run spinup deploy --dry-run --offline --env <environment>.")
	}
	if o.Resume || o.Redeploy {
		return offlineError("--offline cannot combine with --resume or --redeploy")
	}
	if err := ctx.Err(); err != nil {
		return offlineError("the preview was cancelled")
	}
	return assembleOffline(ctx, o, d)
}

// offlineResult reports structure only. It never asserts that a deploy can serve traffic.
type offlineResult struct {
	Mode        string        `json:"mode"`
	Valid       bool          `json:"valid"`
	DeployReady bool          `json:"deploy_ready"`
	Files       []offlineFile `json:"files"`
	SecretNames []string      `json:"secret_names"`
	Unresolved  []string      `json:"unresolved"`
	Unverified  []string      `json:"unverified"`
}

type offlineFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

var offlineSecretName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

func assembleOffline(ctx context.Context, o Options, d Deps) error {
	names := slices.Clone(o.SecretNames)
	slices.Sort(names)
	names = slices.Compact(names)
	inventory := map[string]string{}
	for _, name := range names {
		if !offlineSecretName.MatchString(name) {
			return offlineError("a supplied secret name must match ^[A-Z_][A-Z0-9_]*$")
		}
		inventory[name] = ""
	}
	dir := o.Dir
	if dir == "" {
		dir = "."
	}
	root, err := project.FindRoot(dir)
	if err != nil {
		return offlineError("spinup.toml was not found")
	}
	if err := offlineSource(root, project.ConfigFile); err != nil {
		return err
	}
	config, err := project.Load(root)
	if err != nil {
		return offlineError("spinup.toml cannot be parsed")
	}
	if err := config.Validate(); err != nil {
		return offlineError("spinup.toml is invalid: " + stripTry(err.Error()))
	}
	env, err := config.ResolveEnv(o.Env)
	if err != nil {
		return offlineError(stripTry(err.Error()))
	}
	if err := offlineSource(root, "deploy/environments/"+env.Name+".toml"); err != nil {
		return err
	}
	if err := checkProjectAppEnv(root, env.Name); err != nil {
		return err
	}
	l := &local{root: root, app: config.App.Name, env: env, sidecars: config.Services, behavior: config.EffectiveBehaviorVersion()}
	l.jobs = slices.Contains(config.Modules, "jobs")
	l.otel = slices.Contains(config.Modules, "monitoring") && config.Monitoring.Profile != "none"
	if l.envFile, err = LoadEnvFile(root, env.Name); err != nil {
		return err
	}
	if err := ValidateEnv(env.Name, l.envFile.Env, inventory); err != nil {
		return err
	}
	// Check directory components before any release source can be read.
	if err := offlineSource(root, "deploy"); err != nil {
		return err
	}
	if err := offlineDeploySources(root); err != nil {
		return err
	}
	if err := loadReleaseSources(l); err != nil {
		return err
	}
	if err := offlineManaged(root, l.files); err != nil {
		return err
	}

	// This checks only static backup declarations. Supplied names have no values.
	need, err := backupSecrets(root, config, nil)
	if err != nil {
		return err
	}
	if slices.Contains(config.Modules, "monitoring") && config.Monitoring.Profile != "none" {
		need = append(need, "GRAFANA_ADMIN_PASSWORD")
	}
	if slices.Contains(config.Modules, "backups") && config.Backups.Backend == "walg" {
		need = append(need, "WALG_LIBSODIUM_KEY", "WALG_S3_PREFIX")
	}
	need = append(need, requiredSecrets...)
	for _, s := range l.sidecars {
		need = append(need, s.Secrets...)
	}
	slices.Sort(need)
	missing := []string{}
	for _, name := range slices.Compact(need) {
		if _, ok := inventory[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return offlineProblem("required secret names are missing: "+strings.Join(missing, ", "), "repeat --secret-name <NAME> for each required secret.")
	}
	result := offlineResult{Mode: "offline", Valid: true, Files: []offlineFile{}, SecretNames: names,
		Unresolved: []string{"DEPLOY_GID", "DEPLOY_UID", "SPINUP_COLOR"}, Unverified: []string{"images", "remote_state", "secret_values"}}
	origin := env.PublicURL
	if origin == "" {
		origin = "https://preview.invalid"
		result.Unresolved = append(result.Unresolved, "PUBLIC_ORIGIN", "PUBLIC_HOST")
	}
	if l.origin, l.site, err = publicOrigin(origin, ""); err != nil {
		return offlineError("the public origin is invalid")
	}
	head, err := d.Exec.Run(ctx, runexec.Cmd{Name: "git", Args: []string{"rev-parse", "HEAD"}, Dir: root})
	if err != nil {
		return offlineError("git cannot read HEAD")
	}
	l.sha = strings.TrimSpace(string(head.Stdout))
	if !shaPattern.MatchString(l.sha) {
		return offlineError("git returned an invalid HEAD")
	}
	f := &flow{o: o, d: d, l: l, color: Blue, uid: "1000", gid: "1000"}
	for _, target := range l.targets() {
		name := l.app + "-" + target
		if l.sidecar(target) {
			name = services.ImageName(l.app, target)
		}
		f.images = append(f.images, Image{Service: target, Ref: name + ":preview-" + l.sha[:12]})
		result.Unresolved = append(result.Unresolved, strings.ToUpper(target)+"_IMAGE")
	}
	files, err := f.releaseFiles()
	if err != nil {
		return err
	}
	if err := offlineReferences(files); err != nil {
		return err
	}
	preview, err := os.MkdirTemp("", "spinup-preview-*")
	if err != nil {
		return offlineError("a private temporary directory cannot be created")
	}
	defer func() { _ = os.RemoveAll(preview) }()
	for _, file := range files {
		name := filepath.Join(preview, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return offlineError("a release directory cannot be created")
		}
		if err := os.WriteFile(name, file.Data, 0600); err != nil {
			return offlineError("a release file cannot be written")
		}
		result.Files = append(result.Files, offlineFile{Path: file.Path, SHA256: fmt.Sprintf("%x", sha256.Sum256(file.Data))})
	}
	for _, color := range []string{Blue, Green} {
		envData, err := dotEnv(l.envPairs(color, f.images, f.uid, f.gid))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(preview, ".env"), envData, 0600); err != nil {
			return offlineError("the preview environment cannot be written")
		}
		if err := offlineCompose(ctx, d.Exec, preview, l.app+"-"+color, ColorComposeFiles(sidecarSpecs(l.sidecars))); err != nil {
			return err
		}
	}
	for _, file := range files {
		if file.Path == ".env" {
			if err := os.WriteFile(filepath.Join(preview, ".env"), file.Data, 0600); err != nil {
				return offlineError("the preview environment cannot be written")
			}
		}
	}
	if err := offlineCompose(ctx, d.Exec, preview, l.app, edgeComposeFiles(l.files)); err != nil {
		return err
	}
	slices.Sort(result.Unresolved)
	if err := ctx.Err(); err != nil {
		return offlineError("the preview was cancelled")
	}
	if o.JSON {
		if err := json.NewEncoder(o.Out).Encode(result); err != nil {
			return offlineError("the JSON result cannot be written")
		}
		return nil
	}
	if _, err := fmt.Fprintf(o.Out, "Offline release structure is valid. Deploy readiness remains unverified.\nUnresolved: %s\n", strings.Join(result.Unresolved, ", ")); err != nil {
		return offlineError("the preview result cannot be written")
	}
	return nil
}

// offlineSource rejects links before a configuration loader can follow them.
func offlineSource(root, name string) error {
	current := root
	for _, part := range strings.Split(name, "/") {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return offlineError(name + " is not an accessible regular source")
		}
	}
	return nil
}

// offlineDeploySources rejects a secrets directory before release assembly reads any file.
func offlineDeploySources(root string) error {
	base := filepath.Join(root, "deploy")
	return filepath.WalkDir(base, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return offlineError("the deployment sources cannot be inspected")
		}
		if entry.Name() == "secrets" {
			return offlineError("a deployment source uses the reserved secrets directory")
		}
		if entry.IsDir() && (name == filepath.Join(base, "environments") || name == filepath.Join(base, "cloud-init")) {
			return filepath.SkipDir
		}
		return nil
	})
}

// offlineManaged checks only deployment sources. Other lock entries can identify secrets.
func offlineManaged(root string, files []releaseFile) error {
	if err := offlineSource(root, project.LockFile); err != nil {
		return err
	}
	lock, err := manifest.Load(filepath.Join(root, project.LockFile))
	if err != nil {
		return offlineError("spinup.lock cannot be parsed or validated")
	}
	contents := map[string][]byte{}
	for _, file := range files {
		contents[file.Path] = file.Data
	}
	names := make([]string, 0, len(lock.Files))
	for name := range lock.Files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		entry := lock.Files[name]
		rel, selected := strings.CutPrefix(name, "deploy/")
		if !selected || entry.Class != manifest.Managed || slices.Contains(excludedDeployFiles, rel) || strings.HasPrefix(rel, "environments/") || strings.HasPrefix(rel, "cloud-init/") || strings.HasPrefix(path.Base(rel), ".") {
			continue
		}
		data, ok := contents[rel]
		// Both backup overrides are managed, even when assembly selects only one.
		if !ok && (rel == "compose.backups.yml" || rel == "compose.backups-walg.yml") {
			if err := offlineSource(root, name); err != nil {
				return err
			}
			data, err = os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
			if err != nil {
				return offlineError(name + " cannot be read")
			}
			ok = true
		}
		if !ok || manifest.Hash(data) != entry.Hash {
			return offlineError(name + " is missing or differs from its managed hash")
		}
	}
	return nil
}

func offlineCompose(ctx context.Context, runner runexec.Runner, dir, project string, files []string) error {
	if err := ctx.Err(); err != nil {
		return offlineError("the preview was cancelled")
	}
	args := []string{"compose", "--project-directory", dir, "--env-file", filepath.Join(dir, ".env"), "-p", project, "--profile", "*"}
	for _, file := range files {
		args = append(args, "-f", filepath.Join(dir, file))
	}
	args = append(args, "config", "--format", "json")
	_, err := runner.Run(ctx, runexec.Cmd{Name: "docker", Args: args, Dir: dir, ReplaceEnv: true,
		Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir}})
	if err != nil {
		if ctx.Err() != nil {
			return offlineError("the preview was cancelled")
		}
		return offlineError("local Compose configuration validation failed. The Compose CLI must be installed")
	}
	return nil
}

// offlineReferences validates every file that Compose can read before invoking it.
// File references cannot use interpolation or refer to a source outside the bundle.
func offlineReferences(files []releaseFile) error {
	bundle := map[string][]byte{}
	for _, file := range files {
		if !fs.ValidPath(file.Path) || strings.ContainsAny(file.Path, `\:$`) {
			return offlineError("a release path is invalid")
		}
		bundle[file.Path] = file.Data
	}
	reference := func(base, name string) (string, error) {
		if !fs.ValidPath(name) || strings.ContainsAny(name, `\:$`) {
			return "", offlineError("a Compose file reference is not a literal relative path")
		}
		target := path.Join(base, name)
		if _, ok := bundle[target]; !ok {
			return "", offlineError("a Compose file reference is absent from the release bundle")
		}
		return target, nil
	}
	var checkFiles func(string, any, bool) error
	checkFiles = func(base string, value any, long bool) error {
		switch v := value.(type) {
		case string:
			_, err := reference(base, v)
			return err
		case []any:
			for _, entry := range v {
				if item, ok := entry.(map[string]any); ok && long {
					name, ok := item["path"].(string)
					if !ok {
						return offlineError("a Compose environment file has no literal path")
					}
					if _, err := reference(base, name); err != nil {
						return err
					}
				} else if err := checkFiles(base, entry, false); err != nil {
					return err
				}
			}
			return nil
		default:
			return offlineError("a Compose file reference has an unsupported form")
		}
	}
	checked := map[string]bool{}
	active := map[string]bool{}
	var checkDocument func(string) error

	checkDocument = func(name string) error {
		if active[name] {
			return offlineError("Compose file references contain a cycle")
		}
		if checked[name] {
			return nil
		}
		var document map[string]any
		if err := yaml.Unmarshal(bundle[name], &document); err != nil {
			return offlineError("a Compose source is not valid YAML")
		}
		active[name] = true
		base := path.Dir(name)
		// Only schema fields can identify files. Labels and environment keys are arbitrary data.
		for _, section := range []string{"configs", "secrets", "services"} {
			entries, _ := document[section].(map[string]any)
			for _, key := range slices.Sorted(maps.Keys(entries)) {
				item, _ := entries[key].(map[string]any)
				if section != "services" {
					if file, ok := item["file"]; ok {
						if err := checkFiles(base, file, false); err != nil {
							return err
						}
					}
					continue
				}
				for _, field := range []string{"env_file", "label_file"} {
					if value, ok := item[field]; ok {
						if err := checkFiles(base, value, field == "env_file"); err != nil {
							return err
						}
					}
				}
				extension, _ := item["extends"].(map[string]any)
				if file, ok := extension["file"]; ok {
					name, ok := file.(string)
					if !ok {
						return offlineError("a Compose extension has no literal path")
					}
					ref, err := reference(base, name)
					if err != nil {
						return err
					}
					if err := checkDocument(ref); err != nil {
						return err
					}
				}
			}
		}
		if value, ok := document["include"]; ok {
			includes, ok := value.([]any)
			if !ok {
				return offlineError("a Compose include must contain a list of release files")
			}
			for _, item := range includes {
				target := item
				if long, ok := item.(map[string]any); ok {
					target = long["path"]
					if directory, ok := long["project_directory"]; ok && directory != "." {
						return offlineError("a Compose include changes the release directory")
					}
					if env, ok := long["env_file"]; ok {
						if err := checkFiles(base, env, true); err != nil {
							return err
						}
					}
				}
				paths := []any{target}
				if list, ok := target.([]any); ok {
					paths = list
				}
				for _, item := range paths {
					name, ok := item.(string)
					if !ok {
						return offlineError("a Compose include has no literal path")
					}
					ref, err := reference(base, name)
					if err != nil {
						return err
					}
					if err := checkDocument(ref); err != nil {
						return err
					}
				}
			}
		}
		delete(active, name)
		checked[name] = true
		return nil
	}

	for _, file := range files {
		if path.Dir(file.Path) == "." && strings.HasPrefix(file.Path, "compose") && strings.HasSuffix(file.Path, ".yml") {
			if err := checkDocument(file.Path); err != nil {
				return err
			}
		}
	}
	return nil
}
