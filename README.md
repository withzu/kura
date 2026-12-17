# kura

**A product by [The Zu Company](https://thezucompany.com).** Open source under the MIT license.

kura is a tiny, low resource Docker image that backs up your Git repositories to S3 on a schedule.

It discovers every repository of your GitHub organizations and users (or takes an explicit list of any Git URLs), packs each one into a single [git bundle](https://git-scm.com/docs/git-bundle) and uploads it to any S3 compatible storage. Repositories that did not change since the last snapshot are skipped without cloning anything.

* **Small:** about 35 MB image, one static Go binary plus `git` and `ssh`.
* **Cheap:** refs are compared with `git ls-remote` first, so unchanged repos cost one request. Bundles are streamed straight into S3.
* **Restorable with plain git:** every snapshot is a regular `.bundle` file. `git clone snapshot.bundle` is all you need.
* **Flexible auth:** GitHub App, personal access token, SSH key, or anonymous for public repos.
* **Any S3:** AWS, Cloudflare R2, Backblaze B2, Hetzner, Wasabi, Garage, RustFS, MinIO and friends.
* **Configured only via environment variables.**

## Quick start

```yaml
services:
  kura:
    image: ghcr.io/withzu/kura:latest
    restart: unless-stopped
    environment:
      TZ: Europe/Berlin
      KURA_SCHEDULE: "0 3 * * *"
      KURA_GITHUB_TOKEN: ${GITHUB_TOKEN}
      KURA_GITHUB_ORGS: my-org
      KURA_S3_ENDPOINT: https://fsn1.your-objectstorage.com
      KURA_S3_BUCKET: git-backups
      KURA_S3_ACCESS_KEY: ${S3_ACCESS_KEY}
      KURA_S3_SECRET_KEY: ${S3_SECRET_KEY}
```

```bash
docker compose up -d
```

The production example in [docker-compose.yml](docker-compose.yml) uses a GitHub App, Docker secrets, a read only filesystem, a persistent cache and resource limits. To try kura locally with a bundled S3 server, use [examples/local](examples/local/docker-compose.yml).

## Authentication

### GitHub App (recommended for organizations)

No personal account involved, read only, scoped to exactly the repositories you pick, and tokens rotate automatically every hour.

1. Create a GitHub App in your organization settings under *Developer settings*. Disable the webhook.
2. Grant the repository permissions **Contents: Read** and **Metadata: Read**. Nothing else.
3. Generate a private key and install the app on every account or organization you want to back up.
4. Save the private key next to your `docker-compose.yml`, make it readable for the container user (see [Reading values from files](#reading-values-from-files)) and configure kura:

```bash
chown 10001 secrets/github-app.pem && chmod 400 secrets/github-app.pem
```

```yaml
services:
  kura:
    environment:
      KURA_GITHUB_APP_ID: "123456"
      KURA_GITHUB_APP_PRIVATE_KEY_FILE: /run/secrets/github_app_key
    secrets:
      - github_app_key

secrets:
  github_app_key:
    file: ./secrets/github-app.pem
```

kura backs up all repositories of all installations. Use `KURA_GITHUB_ORGS` or `KURA_GITHUB_USERS` to limit it to certain accounts, or `KURA_GITHUB_APP_INSTALLATION_ID` to a single installation.

### Personal access token

```yaml
environment:
  KURA_GITHUB_TOKEN: ${GITHUB_TOKEN}
```

Fine grained tokens need read access to *Contents* and *Metadata*. With only a token set, kura backs up every repository owned by the token's user, including private ones.

### SSH key

Works with GitHub, GitLab, Gitea, Bitbucket, your own server, or a GitHub machine user. Repositories can be given as `git@host:owner/repo.git` or `ssh://` URLs. Set `KURA_GIT_PROTOCOL=ssh` to also clone discovered GitHub repositories over SSH.

```yaml
environment:
  KURA_SSH_KEY_FILE: /run/secrets/ssh_key
  KURA_REPOS: |
    git@gitlab.com:my-group/api.git
    ssh://git@git.example.com:2222/infra/terraform.git
```

Host keys for GitHub are fetched from the GitHub API over HTTPS. For other hosts, pin them with `KURA_SSH_KNOWN_HOSTS` (the content of a `known_hosts` file). Without it, unknown hosts are trusted on first use.

### Anonymous and other hosts

Public repositories need no credentials at all. For HTTPS on other hosts, credentials can go into the URL, for example `https://oauth2:${GITLAB_TOKEN}@gitlab.com/group/repo.git`.

## What gets backed up

| Configuration | Repositories |
| --- | --- |
| GitHub App | all repositories of all installations |
| only `KURA_GITHUB_TOKEN` | every repository owned by the token's user |
| `KURA_GITHUB_USERS` | repositories owned by these users |
| `KURA_GITHUB_ORGS` | repositories of these organizations |
| `KURA_REPOS` | explicit list of `owner/repo` (GitHub) or full URLs of any Git host |

All sources can be combined and are deduplicated. Each bundle contains all branches, all tags and `HEAD`. Pull request refs, issues, wikis and LFS objects are not included.

By default every snapshot contains the full history of every branch and tag. With `KURA_HISTORY=latest` it only contains the current state: each branch and tag is stored as a single commit without parents that keeps the files, message, author and dates of its tip. Signatures are dropped because they no longer match. Snapshots get much smaller and commits removed from a branch stop appearing in new snapshots, but you can no longer go back to an earlier commit, and the restored commits have new hashes, so existing clones do not share history with a restore.

## Configuration

Every variable can also be read from a file by appending `_FILE`, which works nicely with Docker secrets. kura never writes tokens to disk or passes them as command line arguments. SSH keys are only written to a private temporary directory because `ssh` requires a key file.

### Reading values from files

The path in a `_FILE` variable is read **inside the container**, so a file on the host has to be mounted first, either as a Docker secret like in [docker-compose.yml](docker-compose.yml) or as a volume:

```yaml
volumes:
  - /root/kura/github-app.pem:/run/secrets/github_app_key:ro
```

kura runs as the unprivileged user `kura` with UID `10001`. Docker Compose mounts secrets and volumes with the permissions of the host file, so a key that only root may read (`600 root:root`) cannot be read by kura. Give UID `10001` read access on the host:

```bash
chown 10001 /root/kura/github-app.pem && chmod 400 /root/kura/github-app.pem
```

If the file is missing or not readable, the variable counts as unset. For a GitHub App this shows up as `KURA_GITHUB_APP_ID and KURA_GITHUB_APP_PRIVATE_KEY must be set together`. To check what the container sees:

```bash
docker compose run --rm --entrypoint head kura -n 1 /run/secrets/github_app_key
```

### Schedule and behaviour

| Variable | Default | Description |
| --- | --- | --- |
| `KURA_SCHEDULE` | `@daily` | Cron expression (`0 3 * * *`), descriptor (`@hourly`, `@every 6h`) or `once` to run a single backup and exit |
| `KURA_RUN_ON_START` | `true` | Run a backup immediately when the container starts |
| `KURA_RETENTION` | `10` | Snapshots kept per repository. `0` keeps everything |
| `KURA_HISTORY` | `full` | `full` keeps the complete history, `latest` keeps only the current state of each branch and tag. See [What gets backed up](#what-gets-backed-up). |
| `KURA_CONCURRENCY` | `2` | Repositories processed in parallel |
| `KURA_CACHE_DIR` | | Keep bare clones here between runs so only new objects are fetched. Mount a volume. Not used with `KURA_HISTORY=latest`. |
| `KURA_WORK_DIR` | `/tmp` | Scratch space for clones when no cache dir is set |
| `TZ` | `UTC` | Time zone used for the schedule |

### Sources and credentials

| Variable | Default | Description |
| --- | --- | --- |
| `KURA_GITHUB_APP_ID` | | GitHub App ID |
| `KURA_GITHUB_APP_PRIVATE_KEY` | | GitHub App private key (PEM) |
| `KURA_GITHUB_APP_INSTALLATION_ID` | | Only use this installation |
| `KURA_GITHUB_TOKEN` | | GitHub token, falls back to `GITHUB_TOKEN`. Cannot be combined with a GitHub App. |
| `KURA_GITHUB_USERS` | | Users whose repositories are backed up |
| `KURA_GITHUB_ORGS` | | Organizations whose repositories are backed up |
| `KURA_GITHUB_INCLUDE_FORKS` | `false` | Include forks |
| `KURA_GITHUB_INCLUDE_ARCHIVED` | `true` | Include archived repositories |
| `KURA_GITHUB_API_URL` | `https://api.github.com` | Change for GitHub Enterprise Server |
| `KURA_INCLUDE` | | Only back up discovered repos matching these globs, for example `my-org/api-*` |
| `KURA_EXCLUDE` | | Skip discovered repos matching these globs |
| `KURA_REPOS` | | Extra repositories: `owner/repo`, `https://`, `ssh://` or `git@host:path` |
| `KURA_GIT_PROTOCOL` | `https` | `ssh` clones discovered GitHub repositories over SSH |
| `KURA_SSH_KEY` | | Private SSH key |
| `KURA_SSH_KNOWN_HOSTS` | | Pinned host keys in `known_hosts` format. Enables strict checking. |

Lists are separated by commas, spaces or newlines, so YAML block scalars work fine.

### Storage

| Variable | Default | Description |
| --- | --- | --- |
| `KURA_S3_BUCKET` | | **Required.** Target bucket |
| `KURA_S3_ENDPOINT` | `https://s3.amazonaws.com` | S3 endpoint. Use `http://` for plain HTTP. |
| `KURA_S3_REGION` | | Region, falls back to `AWS_REGION` |
| `KURA_S3_ACCESS_KEY` | | Access key, falls back to `AWS_ACCESS_KEY_ID`. If unset, IAM instance credentials are used. |
| `KURA_S3_SECRET_KEY` | | Secret key, falls back to `AWS_SECRET_ACCESS_KEY` |
| `KURA_S3_PREFIX` | | Key prefix inside the bucket |
| `KURA_S3_PATH_STYLE` | `false` | Force path style requests (needed by most self hosted servers) |
| `KURA_S3_CREATE_BUCKET` | `false` | Create the bucket if it does not exist |

### Monitoring

| Variable | Default | Description |
| --- | --- | --- |
| `KURA_HEALTHCHECK_URL` | | Receives a `POST` after every successful run (healthchecks.io, Uptime Kuma push, ...) |
| `KURA_HEALTHCHECK_FAIL_URL` | | Receives a `POST` with the error after a failed run |
| `KURA_LOG_FORMAT` | `text` | `text` or `json` |
| `KURA_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

## Storage layout

```
<bucket>/<prefix>/<host>/<owner>/<repo>/<timestamp>.bundle
```

For example `git-backups/github.com/withzu/kura/20261122T030000Z.bundle`. A new snapshot is only written when a branch, tag or the default branch changed, or when `KURA_HISTORY` was switched. Older snapshots beyond `KURA_RETENTION` are deleted.

## Restore

```bash
aws s3 cp s3://git-backups/github.com/withzu/kura/20261122T030000Z.bundle kura.bundle
```

```bash
git clone kura.bundle kura
```

To push it back to a new remote including all branches and tags:

```bash
git clone --mirror kura.bundle kura.git && cd kura.git && git push --mirror https://github.com/withzu/kura.git
```

## Running once

Use `KURA_SCHEDULE=once` to run a single backup and exit, for example from a Kubernetes CronJob or a systemd timer. The exit code is `0` on success, `1` if any repository failed and `2` for invalid configuration.

```bash
docker run --rm -e KURA_SCHEDULE=once -e KURA_GITHUB_TOKEN -e KURA_S3_BUCKET=git-backups -e KURA_S3_ACCESS_KEY -e KURA_S3_SECRET_KEY ghcr.io/withzu/kura
```

## Development

```
cmd/kura        entrypoint, scheduler, logging
internal/kura   discovery, auth, backup, storage
```

```bash
go test ./...
```

```bash
docker build -t kura .
```

## About

kura is built and maintained by [The Zu Company](https://thezucompany.com). We build small, focused tools that do one job well. Issues and pull requests are welcome.

Released under the [MIT](LICENSE) license. Copyright (c) 2026 The Zu Company.
