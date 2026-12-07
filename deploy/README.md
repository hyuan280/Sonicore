# Sonicore Docker Deployment

## Quick Start: Pull from GHCR

Use the complete [Compose example in the project README](../README.md#docker-compose推荐) to deploy the latest GHCR images on Linux amd64. To pin a release, replace both `image` references in the example with the exact references from that release's `sonicore-images.json`.

## Configuration

The README's GHCR example defines settings directly in `compose.yaml` under `environment`; keep the filled-in file private. For source builds with `deploy/docker-compose.yml`, copy `deploy/.env.example` to `deploy/.env` and edit it. If an existing source deployment customized `.env.example`, migrate those settings to `.env` before recreating the containers.

```bash
# Change JWT secret (required for production)
# Change database password
# Edit compose.yaml for GHCR, or deploy/.env for source builds.
docker compose up -d
```

### Required Changes for Production

```bash
# Generate a secure JWT secret
openssl rand -hex 32
# Paste into your deployment config as SONICORE_JWT_SECRET.
```

The README's Compose example shares `POSTGRES_PASSWORD` with Sonicore using a YAML anchor. When using the source-build Compose file, set `POSTGRES_PASSWORD` and `SONICORE_DATABASE_PASSWORD` to the same value. For an initialized PostgreSQL volume, updating the Compose configuration does not change the existing database user's password; rotate it in PostgreSQL as well.

### Data Directories

The container expects two host directories mounted as volumes:

| Host path | Container path | Purpose |
|-----------|---------------|---------|
| Set via `MUSIC_DIR` | `/opt/sonicore/music` | Music files (read-only) |
| Set via `DATA_DIR` | `/opt/sonicore/data` | App data (images, cache) |

Default values (if not set in environment):

```bash
MUSIC_DIR=/opt/sonicore/music
DATA_DIR=/opt/sonicore/data
```

For the GHCR example, edit the host paths directly under `sonicore.volumes`. For source builds, set these keys in `.env`:

```bash
MUSIC_DIR=/path/to/your/music
DATA_DIR=/path/to/data
```

Create the directories before starting. The data directory must be writable by container UID `1000`; the music directory is mounted read-only. In the Web UI, add `/opt/sonicore/music` as the library path.

## Service Architecture

```
Host:2880 ──────────→ nginx:2880  ─┬──→ sonicore:4530 ──→ postgres:5432
127.0.0.1:28880 ────→ nginx:28880 ─┘         │
                           │                 └──────────→ redis:6379
                           └── static files in the nginx image
```

| Service | Internal port | Exposed | Purpose |
|---------|--------------|---------|---------|
| nginx | 2880, 28880 | 2880, 127.0.0.1:28880 | Static files and reverse proxy; 28880 is for a host reverse proxy |
| sonicore | 4530 | — | Go application server |
| postgres | 5432 | — | Database |
| redis | 6379 | — | Cache, session store |

For local builds and development, see [Contributing and Development](../README.md#贡献和开发--contributing-and-development).

## Publishing Images

GitHub Actions builds and publishes both Linux amd64 images to GitHub Container Registry when a version tag such as `v1.2.3` is pushed:

```bash
git tag v1.2.3
git push origin v1.2.3
```

For this repository, the published images are `ghcr.io/hyuan280/sonicore:v1.2.3` (backend) and `ghcr.io/hyuan280/sonicore-web:v1.2.3` (nginx and frontend). Both images use the Git tag as their version. The workflow uses GitHub Actions' built-in `GITHUB_TOKEN`; no registry secret is needed.

A version is ready when its published GitHub Release includes `sonicore-images.json`. This file lists the exact `image@sha256:…` references for both images. Use those references together for deployment: the two registry tags are pushed separately and may be incomplete if a run fails before publishing the release.

After publishing, the workflow updates both `latest` tags from the highest stable version with a published manifest. The registry updates these tags independently; use the manifest's digests when you need an exact pair.

## Directory Structure

```
deploy/
├── docker-compose.yml          # Shared services and source build targets
├── .env.example                # Local environment template
├── README.md             # This file
└── nginx/
    └── sonicore.conf     # nginx reverse proxy config
```

## Production Considerations

- **JWT Secret** — always regenerate with `openssl rand -hex 32`
- **Database Password** — change `POSTGRES_PASSWORD` / `SONICORE_DATABASE_PASSWORD`
- **Data Persistence** — ensure `DATA_DIR` points to a backed-up location
- **SSL Termination** — add a reverse proxy (e.g., Caddy, Traefik) in front of nginx for HTTPS
