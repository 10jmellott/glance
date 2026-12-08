# Installing on TrueNAS SCALE (Install via YAML)

This installs the fork's image (`ghcr.io/10jmellott/glance`) as a TrueNAS SCALE custom app. The compose file below follows the conventions of the [community catalog Glance app](https://apps.truenas.com/catalog/glance_community/) ([source](https://github.com/truenas/apps/tree/master/ix-dev/community/glance)):

| Convention | Catalog app | This guide |
| --- | --- | --- |
| Run as | `568:568` (host `apps` user/group) | Same |
| Web UI port | Host `30426` | Host `30426` → container `8080` |
| Config mount | `/app/config` | Same, as a host path |
| First-run config | Helper container writes a default `glance.yml` if none exists | `glance-init` service does the same |
| Health check | `wget` on `/api/healthz` | Same |
| Extra env vars | Free-form list | `environment:` block |

Tested against: Docker Compose locally with the same file (seed, start, healthy, re-run leaves existing config alone). **Not yet tested on a TrueNAS box.** The TrueNAS UI steps come from TrueNAS docs for 24.10 and later.

## Prerequisites

- TrueNAS SCALE **24.10 (Electric Eel) or later**. Earlier releases used Kubernetes and don't have *Install via YAML*.
- An apps pool configured (**Apps → Configuration → Choose Pool**).
- The image is pullable. Either the GHCR package is public, or you added GHCR registry credentials. See [container-image.md](container-image.md#one-time-setup).
- The tag you use exists. `:latest` is only published after the first `v*` tag. On a fresh fork, use `:main` in both services until you cut a release.

## 1. Create the config dataset

1. **Datasets →** select your apps parent dataset (e.g. `tank/apps`) **→ Add Dataset**.
2. Name it `glance`, and set the preset to **Apps**.
3. Edit the dataset's permissions so user `apps` (568) and group `apps` (568) can read and write. With the *Apps* preset, adding an ACL entry for `apps` with *Modify* is enough.

Result: `/mnt/tank/apps/glance`. Use your own pool/dataset path everywhere below.

> If you skip this step and point at a path that doesn't exist, Docker creates it as `root`, and `glance-init` fails with "Permission denied".

## 2. Install via YAML

1. **Apps → Discover Apps →** the **⋮** menu (top right) **→ Install via YAML**.
2. **Name:** `glance` (lowercase alphanumeric only).
3. **Custom Config:** paste the YAML below, after editing the values marked `# EDIT`.
4. **Save.** TrueNAS pulls the image and starts the stack.

### Compose YAML

<!-- BEGIN TRUENAS YAML -->
```yaml
services:
  # One-shot helper. Writes a starter glance.yml the first time only, then exits.
  # Mirrors the catalog app's "config" container. It never overwrites an existing file.
  glance-init:
    image: ghcr.io/10jmellott/glance:latest          # EDIT: pin a tag (e.g. v0.9.0) for stable installs
    user: "568:568"                                  # REQUIRED: must be able to write the config dir
    entrypoint: ["/bin/sh", "-c"]
    command:
      - |
        if [ -f /app/config/glance.yml ]; then
          echo "glance.yml exists, leaving it alone"
          exit 0
        fi
        echo "No glance.yml found, writing a starter config"
        cat > /app/config/glance.yml <<'YAML'
        server:
          port: 8080
        pages:
          - name: Home
            columns:
              - size: small
                widgets:
                  - type: calendar
                    first-day-of-week: sunday
              - size: full
                widgets:
                  - type: hacker-news
                  - type: lobsters
              - size: small
                widgets:
                  - type: clock
                    hour-format: 12h
        YAML
    volumes:
      - /mnt/tank/apps/glance:/app/config            # EDIT: your dataset path (left side only)
    restart: "no"

  glance:
    image: ghcr.io/10jmellott/glance:latest          # EDIT: same tag as glance-init
    user: "568:568"                                  # REQUIRED: matches dataset owner
    depends_on:
      glance-init:
        condition: service_completed_successfully
    ports:
      - "30426:8080"                                 # EDIT: host port (left side). Container port stays 8080
    volumes:
      - /mnt/tank/apps/glance:/app/config            # EDIT: same path as above
      # OPTIONAL: Docker containers widget. WARNING: ":ro" does NOT make the Docker
      # API read-only. Anything that can reach the socket can control Docker and
      # effectively has root on the host. Prefer a filtering socket proxy (see
      # "Docker containers widget" below) over mounting the socket directly.
      # - /var/run/docker.sock:/var/run/docker.sock:ro
    environment:
      TZ: America/New_York                           # EDIT: OPTIONAL. Any vars you reference as ${VAR} in glance.yml go here too
    healthcheck:
      test: ["CMD", "wget", "-q", "--spider", "http://127.0.0.1:8080/api/healthz"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 10s
    restart: unless-stopped
```
<!-- END TRUENAS YAML -->

### What's required vs. optional

| Section | Required? | Notes |
| --- | --- | --- |
| `services.glance.image` | Yes | GHCR image. Pin a version tag for anything you care about. `:latest` doesn't exist until the first `v*` tag; use `:main` before that. |
| `services.glance.ports` | Yes | Host side is your choice. `30426` matches the catalog app. The container listens on `8080` (from `server.port` in `glance.yml`). If you change that, change the right side too. |
| `services.glance.volumes` (config) | Yes | Must map to `/app/config`. The image's entrypoint is `glance --config /app/config/glance.yml`. |
| `services.glance.user` | Yes for TrueNAS | Keeps files owned by `apps`. Without it the container runs as root. |
| `services.glance.restart` | Yes | `unless-stopped` so it comes back after reboots. |
| `services.glance-init` | Recommended | Without it, create `glance.yml` in the dataset yourself before installing, or Glance exits on start. |
| `depends_on` | Only with `glance-init` | Delete it if you delete `glance-init`. |
| `healthcheck` | Recommended | Drives the app's health status in the TrueNAS UI. |
| `environment` | Optional | `TZ` is a guess at what's useful. Also where you put secrets used via `${VAR}` in `glance.yml`. |

## 3. Open it

Browse to `http://<truenas-ip>:30426`.

Custom YAML apps don't get a **Web UI** button in the Apps screen the way catalog apps do. TrueNAS hasn't documented a supported way to add one for YAML apps ([forum thread](https://forums.truenas.com/t/ability-to-configure-portal-links-when-adding-docker-yaml/22372)). Bookmark the URL.

## Editing the config

The config lives at `/mnt/tank/apps/glance/glance.yml`. Edit it over SMB, from the TrueNAS shell, or with the in-app editor once that lands in this fork. Glance reloads the config when the file changes, so no restart is needed.

Anything that writes the file must keep it readable by 568. Editing as root over the shell can leave a root-owned file; fix it with `chown 568:568 /mnt/tank/apps/glance/glance.yml`.

## Updating

- **Tag pinned:** **Apps → glance → Edit**, change the tag in both services, then **Save**.
- **`latest`:** **Apps → glance → Update** if offered. Otherwise *Edit → Save* without changes forces a re-pull (TrueNAS behavior varies by release, so this is unverified).

## Docker containers widget

The [`docker-containers`](configuration.md#docker-containers) widget needs the Docker API. Mounting `/var/run/docker.sock` gives the container full control of Docker, which is equivalent to root on the TrueNAS host, and `:ro` on the mount doesn't change that. Instead, run a socket proxy that only allows read-only container listing (for example `tecnativa/docker-socket-proxy` with `CONTAINERS=1` and everything else off). Then point Glance at it with `sock-path: tcp://<proxy-host>:2375` in the widget config. This is a suggestion and isn't covered by the tested YAML above.

## Troubleshooting

| Symptom | Likely cause |
| --- | --- |
| Deploy fails pulling the image (`denied` / `unauthorized`) | GHCR package is still private. Make it public or add registry credentials. |
| `glance-init` logs `Permission denied` | Dataset isn't writable by 568. Fix the ACL (step 1). |
| `glance` exits right away, logs mention the config | `glance.yml` is missing or invalid. Check **Apps → glance → Logs**. |
| App shows *Unhealthy* | Container port doesn't match `server.port` in `glance.yml`. |
| `${VAR}` errors on start | The variable is referenced in `glance.yml` but missing from `environment:`. |
