package deployenv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/stopyellingatme/spinup/internal/deploy"
	"github.com/stopyellingatme/spinup/internal/doctor"
	"go.yaml.in/yaml/v3"
)

func init() {
	doctor.Register(doctor.Check{ID: "deploy-env", Title: "Deploy environments", Scope: doctor.Local, Quick: true, Run: runCheck})
}

func runCheck(_ context.Context, c *doctor.Context) doctor.Result {
	if c.Root == "" {
		return doctor.Result{Status: doctor.Skip, Message: "requires a project"}
	}
	if _, err := os.Lstat(filepath.Join(c.Root, "deploy", "app.env")); err == nil {
		return doctor.Result{
			Status:  doctor.Fail,
			Message: "deploy/app.env exists. spinup writes this file from [env] of deploy/environments/<env>.toml, so its values would be lost",
			Try:     "move each value into [env] (or into spinup secrets for a secret), then delete deploy/app.env",
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return doctor.Result{
			Status:  doctor.Fail,
			Message: "cannot check deploy/app.env: " + err.Error(),
			Try:     "check the permissions of deploy/app.env and its directory",
		}
	}
	files, err := filepath.Glob(filepath.Join(c.Root, "deploy", "environments", "*.toml"))
	if err != nil {
		return doctor.Result{Status: doctor.Fail, Message: "cannot list the deploy environments", Try: "check deploy/environments"}
	}
	if len(files) == 0 {
		return doctor.Result{Status: doctor.Skip, Message: "no deploy environments"}
	}
	compose, _ := os.ReadFile(filepath.Join(c.Root, "deploy", "compose.yml"))
	var failures, warnings []string
	for _, file := range files {
		env := strings.TrimSuffix(filepath.Base(file), ".toml")
		config, err := deploy.LoadEnvFile(c.Root, env)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		if err := deploy.CheckAppEnvCompose(compose, config.Env); err != nil {
			failures = append(failures, "deploy/environments/"+env+".toml: "+err.Error())
		}
		names, err := secretNames(c.Root, env)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("secrets/%s.enc.yaml: cannot parse secret names. The deploy will check overlap", env))
			continue
		}
		if err := deploy.ValidateEnv(env, config.Env, names); err != nil {
			failures = append(failures, err.Error())
		}
	}
	if len(failures) > 0 {
		return doctor.Result{Status: doctor.Fail, Message: strings.Join(append(failures, warnings...), "\n"), Try: "correct the deploy environments as each finding directs"}
	}
	if len(warnings) > 0 {
		return doctor.Result{Status: doctor.Warn, Message: strings.Join(warnings, "\n"), Try: "check the encrypted secrets file. The deploy will check overlap after decryption"}
	}
	return doctor.Result{Status: doctor.OK, Message: "the deploy environments use valid plain variables"}
}

// secretNames reads only the keys. It does not decrypt or report values.
func secretNames(root, env string) (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(root, "secrets", env+".enc.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var values map[string]any
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&values); err != nil {
		return nil, err
	}
	if values == nil {
		return nil, errors.New("expected a map of secret names")
	}
	var extra any
	if !errors.Is(decoder.Decode(&extra), io.EOF) {
		return nil, errors.New("expected one secrets document")
	}
	names := make(map[string]string, len(values))
	for name := range values {
		if name != "sops" {
			names[name] = ""
		}
	}
	return names, nil
}
