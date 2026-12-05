# Run Omni-Schema in a container

The Docker image is a statically compiled Go gateway and readiness probe on a
`scratch` base. It has no shell, package manager or Go toolchain. The gateway
runs as UID/GID `65532:65532`, not as root. The build uses the Docker BuildKit
target platform, so both Linux AMD64 and ARM64 builds use the same Dockerfile.

## Local development

From the repository root, with Docker Desktop or a Linux Docker Engine and
Docker Compose v2:

```sh
docker compose -p omni-schema -f Docker/docker-compose.yml up --build -d --wait
curl http://127.0.0.1:8080/readyz
docker compose -p omni-schema -f Docker/docker-compose.yml logs omni-schema
```

The default Compose port is only bound to the host loopback address. Other
machines cannot connect to it through the host's network addresses. Set
`OMNI_HOST_PORT` in your environment to change the local port from `8080` if it
is already occupied.

This configuration selects development mode with no API token, intended only
for trusted local development. It disables the development event endpoint,
drops Linux capabilities, prevents privilege escalation and uses a read-only
root filesystem. The writable paths are the named registry volume at `/data`
and a small temporary filesystem at `/tmp`.

Stop and remove the container without deleting its registry:

```sh
docker compose -p omni-schema -f Docker/docker-compose.yml down
```

Do not use `down -v` unless you intend to erase the stored schemas.

## Build for a target architecture

BuildKit compiles for the requested `TARGETOS` and `TARGETARCH` with CGO
disabled. In the repository root, choose the platform that matches the Linux
host on which you will run the container:

```sh
docker build --platform linux/amd64 -f Docker/Dockerfile -t omni-schema:local-amd64 .
docker build --platform linux/arm64 -f Docker/Dockerfile -t omni-schema:local-arm64 .
docker image inspect omni-schema:local-amd64 --format '{{.Os}}/{{.Architecture}} {{.Config.User}}'
docker image inspect omni-schema:local-arm64 --format '{{.Os}}/{{.Architecture}} {{.Config.User}}'
```

The build stage runs natively on the builder; running an image on a different
architecture still requires an appropriate host or emulator. These commands
create separate local images. Publishing a multi-architecture manifest and
choosing a trusted registry, release tags and signing policy are separate
release tasks; this repository does not automatically publish images.

## Use the gateway privately from another backend

Keep the gateway off the public internet. Put it on a user-defined Docker
network with the backend that needs to call it. For example, create a dedicated
network (once), a named persistence volume, and a container using the matching
local image:

```sh
docker network create --internal omni-backend
docker volume create omni-registry-data
docker run -d --name omni-schema --network omni-backend \
  --mount type=volume,source=omni-registry-data,target=/data \
  --read-only --tmpfs /tmp:uid=65532,gid=65532,mode=0700,size=16m \
  --cap-drop ALL --security-opt no-new-privileges:true \
  --env OMNI_ENV=production --env OMNI_DEV_EVENTS=0 \
  --env OMNI_API_TOKEN omni-schema:local-amd64
```

Set a strong, nonempty `OMNI_API_TOKEN` in the shell environment or supply it
from your deployment's secret configuration **before** starting the container.
The `--env OMNI_API_TOKEN` option copies the environment value without placing
the token in the command text. Do not hardcode tokens in images or committed
Compose files. Use your normal deployment secret-management workflow, and
restrict access to the Docker engine because privileged operators can inspect
container environment variables.

Attach the trusted backend service to `omni-backend`, alongside its other
network if needed. It can call `http://omni-schema:8080` using Docker's internal
service name, with `Authorization: Bearer <token>` (or `X-API-Token`). The example
deliberately does not publish a host port. Do not expose the gateway token to
frontend/browser code; the backend should make the authenticated calls. The
gateway token is shared by its authorized clients, not a substitute for the
backend's own user authorization or tenant access controls. Terminate TLS at a
trusted proxy or use a protected transport wherever traffic leaves a trusted
network. For WebSocket subscriptions, preserve the upgrade headers and configure
an idle timeout longer than the heartbeat/read deadline.

See the [API reference](../API_DOCUMENTATION.md) for request formats and
authentication details.

## Registry persistence and ownership

The image defaults to `REGISTRY_PATH=/data/registry_store.json`. A freshly
created Docker named volume is populated from the image's `/data` directory
with ownership `65532:65532`, so no elevated gateway process or startup chown
is needed. Always mount a persistent volume at `/data` for lasting registry
storage; without it, the file only lives in the container's writable layer
and is lost on container replacement. If `--read-only` is set, the mount is
required for schema registration.

Existing volumes retain their original ownership, including those created by
older root-running Compose images. A bind-mounted host directory also retains
its host permissions. Before switching an existing deployment, stop the gateway,
back up the registry and have the storage administrator grant UID/GID
`65532:65532` read/write access to the data directory, including permission to
create and rename files, as well as access to any existing registry file. Do
not make the directory world-writable or switch the gateway back to root.
Mount the entire directory, not just the JSON file: registry updates use a
temporary file and rename operation in that directory.

The registry is file-based, so use a single writer per registry volume. Do not
share that file between multiple gateway replicas. Use a persistent disk and
regular backups where durability matters. Hosts that override `REGISTRY_PATH`
to `/tmp/registry_store.json` (for example, the existing free Render config)
have ephemeral registry storage unless a persistent mount is provided there.

## Health and readiness

Docker's built-in `HEALTHCHECK` runs `/app/healthcheck` directly and checks
`GET /readyz` on `127.0.0.1:$PORT`. It succeeds only on HTTP 200. It does not need
curl, wget or a shell, and it does not send an API token. Docker reports its
result in `docker inspect`; a healthy container indicates readiness, not a
guarantee that future writes will succeed.

For infrastructure with HTTP probes, use `/readyz` to determine whether to
route traffic and `/healthz` for liveness. The health, readiness and metrics
endpoints are available without a token, so restrict network access to them
along with the gateway itself.

## Repeatable smoke test

The repository includes a PowerShell 7 smoke script that builds a local image,
creates a unique disposable container and volume, and publishes a dynamically
assigned loopback port. Run it from the repository root:

```powershell
pwsh -NoProfile -File scripts/container-smoke.ps1 -Platform linux/amd64
pwsh -NoProfile -File scripts/container-smoke.ps1 -Platform linux/arm64
```

You can pass `-SkipBuild` to test an already-built image with the same default
tag (or use `-Image <tag>`). The test checks the target platform, non-root user,
Docker health check, HTTP health/readiness, a rejected unauthenticated
production request, JSON/CBOR round trip, Protobuf schema registration and
schema-aware conversion. It repeats the schema lookup and conversion after
both a container restart and a complete container replacement with its
original named volume. Temporary test containers and volumes are removed at
the end; the built test images remain available locally for inspection.

It uses a generated temporary token and never requires a production secret,
remote host, or registry publication. ARM64 execution on an AMD64 host requires
emulation support; a native ARM64 runner can execute the same command.

## Image publication

The repository has no existing release workflow or selected image registry.
Builds and smoke tests create local images only. Versioned publication is deferred
until the maintainer chooses a registry, version/tag policy, and release trigger.
No workflow should publish on branch pushes without that decision. A future
release job should run these checks, build both architectures, and attach an
immutable version tag and digest before publication.
