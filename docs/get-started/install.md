---
title: Install spinup
parent: Get started
nav_order: 1
---

# Install spinup

Install the `spinup` binary with one command. It takes about a minute.
Then check that your machine has the tools that a generated app needs.

There is no release yet. Build spinup from source:

<!-- doctest: skip -->
```console
$ git clone https://github.com/stopyellingatme/spinup.git
$ make -C spinup install
$ export PATH="$PWD/spinup/bin:$PATH"
$ spinup version
```

[Build from source](#build-from-source) explains each step.
After the first release, the script and Homebrew work as the next sections show.

## Tools you need

spinup runs these tools on your machine. `spinup doctor` checks that they are present, as [Check the install](#check-the-install) shows.

| Tool | Version | Why you need it |
| --- | --- | --- |
| Go | 1.27 or later | Builds and runs the API |
| Bun | The `npm.bun` pin of `stackversions.yaml` or later | Installs the web packages, builds the web app, and runs its tests |
| Docker | 27 or later. `spinup doctor` checks only that the daemon runs. | Runs PostgreSQL and Mailpit in development, and builds images for a deploy |
| git | 2.44 or later | Tracks your app, and `spinup module add` and `spinup upgrade` need it |
| make | Any version | Runs `make install`, which builds spinup from source |

spinup needs no Node binary. Bun runs every JavaScript tool of the web app.
You do not install the Go tools of the app (`sqlc`, `goose`, `oapi-codegen`, `air`) yourself. The app pins them in `api/tools.mod`, and `go tool` runs them.

{: .note }
You build only an API? Then you do not need Bun. Create the app with `--api-only`.

## Build from source

Build from source until the first release. The build needs Go, git, and `make`.
The first build downloads the Go modules, so it needs the network.

<!-- doctest: skip -->
```console
$ git clone https://github.com/stopyellingatme/spinup.git
$ make -C spinup install
$ export PATH="$PWD/spinup/bin:$PATH"
$ spinup version
```

`make install` builds `spinup/bin/spinup`. It stops if the git tree has uncommitted changes.
It prints the version and the folder that holds the templates of this build.

The version of a source build is `0.1.0-alpha.<n>`, where `<n>` is the number of commits in the clone.
Each new commit gives a new version. A new app pins a prerelease tag of the kit.

`make install` saves the templates of each build in `~/.cache/spinup/dev-templates/<version>`.
Keep these folders. A later `spinup upgrade` needs the templates of the version that made the app.
Set `SPINUP_TEMPLATES_DIR` to the `dev-templates` folder. Then run the command from the app folder:

<!-- doctest: skip -->
```console
$ export SPINUP_TEMPLATES_DIR=~/.cache/spinup/dev-templates
$ spinup upgrade
```

To save the templates in another folder, pass `DEV_TEMPLATES=<folder>` to `make install`.
Then set `SPINUP_TEMPLATES_DIR` to that folder.

Do not use a shallow clone (`git clone --depth`). A shallow clone has few commits, so the version number is too low.
If the clone is shallow, run `git fetch --unshallow`. Then build again.

## Install with the script

{: .note }
This works from the first release. Until then, build from source.

The script downloads the release for your system, checks its SHA-256 sum, and installs the binary.
It checks the signature too when `cosign` is on your `PATH`.
It does not run the archive that it downloads.

```sh
# the newest release, into ~/.local/bin
curl -fsSL https://github.com/stopyellingatme/spinup/releases/latest/download/install.sh | sh

# a chosen version, into a chosen folder (replace X.Y.Z with a release number)
curl -fsSL https://github.com/stopyellingatme/spinup/releases/latest/download/install.sh | sh -s -- --version X.Y.Z --dir /usr/local/bin
```

| Option | Meaning | Default |
| --- | --- | --- |
| `--version X.Y.Z` | The release to install | The latest release |
| `--dir DIR` | The folder for the binary | `~/.local/bin` |

You prefer to read the script before you run it? Download `install.sh` from the [releases page](https://github.com/stopyellingatme/spinup/releases), read it, and run `sh install.sh`.
The script needs `curl`, `tar`, and `sha256sum` or `shasum`.

## Install with Homebrew

{: .note }
This works from the first release. Until then, build from source.

Homebrew installs spinup as a cask from the `stopyellingatme/tap` tap:

```sh
brew install --cask stopyellingatme/tap/spinup
```

## Check the install

`spinup version` prints the version of the binary.
`spinup doctor` checks your tools. Run it in an app folder to check all of them.
Outside an app, the `bun` check prints `skip`, because only an app with a web part needs it.

<!-- doctest: skip -->
```console
$ spinup version
spinup v0.9.0 (commit 1a2b3c4, built 2026-11-01T12:00:00Z, go1.27.2)
$ spinup doctor
ok	docker	Docker daemon is available
ok	go-version	go version go1.27.2 linux/amd64
ok	bun	bun 1.4.2
...
```

Each line starts with `ok`, `warn`, `fail`, or `skip`.
Fix each `fail` line before you run `spinup dev`. A `skip` line means that the check does not apply here, for example because you are outside an app.
See [Doctor checks](../reference/doctor-checks.md) for what each check does.

## Update

{: .note }
This works from the first release. Until then, build from source.

`spinup self-update` downloads the newest stable release, checks it, and replaces the binary.

<!-- doctest: skip -->
```console
$ spinup self-update --check
$ spinup self-update
```

| Flag | Effect |
| --- | --- |
| `--check` | Report a newer release and do not install it |
| `--version X.Y.Z` | Install a chosen release |
| `--channel next` | Include prereleases |
| `--require-signature` | Fail unless `cosign` can verify the release signature |

If you installed with Homebrew, `spinup self-update` does not replace the binary. It prints `brew upgrade --cask spinup`, and you run that command.
spinup also checks for a new release at most once a day, and only in a terminal. It sends one anonymous request to GitHub and no telemetry.
Set `SPINUP_NO_UPDATE_CHECK=1` to turn the check off.

Updating spinup does not change your app. To bring new templates into an app, read [Upgrade](../upgrading.md).

## Uninstall

Remove the binary. Your apps keep working, because a generated app does not need spinup to run.

```sh
rm ~/.local/bin/spinup            # installed with the script
rm -r spinup/bin                  # built from source
brew uninstall --cask spinup      # installed with Homebrew
```

spinup keeps a template cache and its downloaded tools in your user cache and data folders.
Run `spinup cache --help` to see the cache commands.

## Windows

`spinup new`, `spinup generate`, `spinup build`, and `spinup upgrade --plan` run natively on Windows.
`spinup dev`, `spinup deploy`, and `spinup server` need WSL2, because they use Linux processes and tools.
The simplest way is to install spinup and all the tools inside a WSL2 distribution and work there.
Read the [Windows policy](../policy/windows.md) for the details.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `spinup: command not found` | The install folder is not on your `PATH` | Add `~/.local/bin` to `PATH`, or use `--dir` with a folder that is on it |
| The script says `cannot install spinup` | A tool, the network, or the version is wrong | Read the line that starts with `Try:` |
| `doctor` says bun is missing or too old | Bun is not on `PATH`, or it is older than the pin | Run `bun upgrade`, or follow the `Try:` line of the check |
| `doctor` says Docker is not available | The Docker daemon is not running | Start Docker Desktop or the Docker service |

## See also

- [Your first app](first-app.md)
- [spinup self-update](../commands/self-update.md)
- [spinup doctor](../commands/doctor.md)
- [Windows policy](../policy/windows.md)
