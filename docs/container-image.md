# Building and publishing the container image (GHCR)

This fork publishes its own image to GitHub Container Registry:

```
ghcr.io/10jmellott/glance
```

Upstream's `release.yaml` (GoReleaser + Docker Hub) is skipped on forks. This fork uses [`.github/workflows/ghcr.yaml`](../.github/workflows/ghcr.yaml) instead.

## Tags

| Trigger | Tags pushed |
| --- | --- |
| Push to `main` | `main`, `sha-<short>` |
| Push a `v*` tag (e.g. `v0.9.0`) | `v0.9.0`, `0.9`, `latest`, `sha-<short>` |
| Push a pre-release-style tag (e.g. `v0.9.0-jm.1`) | `v0.9.0-jm.1`, `latest`, `sha-<short>` |
| Manual run (Actions → *Publish container image (GHCR)* → Run workflow) | Branch name, `sha-<short>` |
| Pull request to `main` | Builds both arches, **pushes nothing** |

Images are multi-arch: `linux/amd64` and `linux/arm64`. TrueNAS SCALE is amd64.

`latest` only moves on a version tag, so a deployment that pins `latest` won't pick up every commit to `main`. Pin `main` if you want that.

> **Fresh fork:** until you push a `v*` tag, only `:main` and `:sha-…` exist, and pulling `:latest` fails with `manifest unknown`. Either cut a release (see [Cutting a release](#cutting-a-release)) or use `:main` in the TrueNAS YAML.

The version shown by `glance --version` and in the UI is set from the tag, or from the branch name for branch builds.

## How the package is tied to the repository

GHCR links a package to a repository through the `org.opencontainers.image.source` label. `docker/metadata-action` sets it to `https://github.com/10jmellott/glance` automatically. Because the workflow pushes with the repository's `GITHUB_TOKEN`, the package also inherits the repository's Actions access. No PAT or extra secrets are needed.

## One-time setup

1. **Enable Actions on the fork.** GitHub disables workflows on new forks. Go to the repo's **Actions** tab and enable them.
2. **Run the workflow once.** Push to `main` or use *Run workflow*. The first push creates the package under **Your profile → Packages → glance**.
3. **Make the package public** (recommended). New GHCR packages are private. TrueNAS can't pull a private image without registry credentials. Go to **Package settings → Danger Zone → Change visibility → Public**.
   - If you keep it private, add GHCR credentials in TrueNAS: **Apps → Configuration → Manage Container Images → Docker Registries** (the exact menu varies by TrueNAS release). Use your GitHub username and a classic PAT with `read:packages`.
4. **Check the link.** On the package page, the sidebar should show the repository. If it doesn't, use **Package settings → Manage Actions access / Connect repository**.

## Building locally

The Dockerfile cross-compiles in the build stage, so multi-arch builds don't run Go under QEMU.

```bash
# Single arch, loaded into the local Docker image store
docker build --build-arg VERSION=dev-local -t ghcr.io/10jmellott/glance:dev .

# Smoke test
docker run --rm -p 8080:8080 -v "$PWD/docs:/app/config:ro" \
  --entrypoint /app/glance ghcr.io/10jmellott/glance:dev --config /app/config/glance.yml
```

## Pushing manually

You only need this if you're bypassing CI.

```bash
# Classic PAT with write:packages (and read:packages)
echo "$GHCR_TOKEN" | docker login ghcr.io -u 10jmellott --password-stdin

docker buildx build \
  --platform linux/amd64,linux/arm64 \
  --build-arg VERSION=v0.9.0-jm.1 \
  --label org.opencontainers.image.source=https://github.com/10jmellott/glance \
  -t ghcr.io/10jmellott/glance:v0.9.0-jm.1 \
  --push .
```

Pass the `--label` on manual pushes. Without it, the package isn't linked to the repo.

## Cutting a release

```bash
git tag v0.9.0-jm.1
git push origin v0.9.0-jm.1
```

A `-jm.N` suffix keeps fork tags from colliding with upstream's tags when you sync. This is a suggestion; any `v*` tag triggers the workflow. Note that `docker/metadata-action` treats a tag with a suffix as a semver pre-release. It still pushes the raw tag and `latest`, but skips the `{{major}}.{{minor}}` tag.
