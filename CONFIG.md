# YAML configuration for dood

dood creates one socket for each sandbox.
All agents that use the same socket have the same permissions.

## Example

This example requires two existing containers named `api` and `db`.
If either container is missing, use [example.yaml](example.yaml).

```yaml
engine: /var/run/docker.sock
directory: /run/dood

roles:
  dev:
    create: true
    grants:
      - targets: [api]
        allow: [exec, restart]
  logs:
    grants:
      - targets: [api, db]
        allow: [logs]

sandboxes:
  a:
    parent: agent-a
    roles: [dev, logs]
    share: [/work]
  b:
    roles: [logs]
```

Both sandboxes can read the logs of `api` and `db`.
Only sandbox `a` can create child containers, run commands in `api`, and restart `api`.

## Required fields

- Set `engine` to the absolute path of the Docker socket on the host.
  Omit the `unix://` prefix.
- Set `directory` to the absolute path of the directory for the sandbox sockets on the host.
- Define at least one sandbox in `sandboxes`.

Each sandbox key and each role name must match `^[a-z0-9][a-z0-9-]{0,47}$`.

## Roles

Define each role in the top-level `roles` map.
List the role names in `sandboxes.<key>.roles`.
Both fields are optional.
A sandbox without roles has no permissions to manage containers or networks.

dood combines the permissions of all roles for each sandbox.
For example, `create: false` in one role cannot cancel `create: true` in another role.

### Child containers

The default value of `roles.<name>.create` is `false`.
If the value is `true`, the sandbox can create and manage its own child containers and networks.
It can also inspect local images.

### Containers with specific names

The default value of `roles.<name>.manage` is `[]`.
Use exact Docker names in this list.
The containers can be absent when dood starts.

This example uses rootless Docker for a user with UID 1000.

```yaml
engine: /run/user/1000/docker.sock
directory: /run/user/1000/dood

roles:
  mcp-manager:
    manage: [internal-mcp-server]

sandboxes:
  omc:
    roles: [mcp-manager]
```

The agent must specify `--name internal-mcp-server` when it creates the container.
dood sends the exact name to Docker without a sandbox prefix.
To restrict creation to this name, omit all roles with `create: true`.
The name does not restrict which local image the agent can use.

dood checks the current name for each request.
The agent can read logs, run commands, start, stop, restart, and remove the container.
These permissions also apply to a replacement that the host creates with the same name.
The agent cannot manage a container that belongs to another dood sandbox.

Use the name or the full container ID for subsequent commands.
The output of `docker ps` excludes containers that the host created directly.
To check a host container, use `docker inspect internal-mcp-server`.

### Grants for existing containers

The default value of `roles.<name>.grants` is `[]`.
Do not specify the same name in both `manage` and `grants` for one sandbox.
Each grant requires a `targets` list and an `allow` list.
Each list must contain at least one item.

- In `targets`, specify each container by its exact name or its full 64-character ID.
  Within one sandbox, use the same identifier for that container in all roles.
- In `allow`, specify the permitted operations for all targets in the grant.
  The valid values are `logs`, `exec`, `start`, `stop`, and `restart`.

The `exec` permission lets the agent run commands inside the target container.
These commands can change files on writable mounts.

## Sandbox mounts

The socket path is `<directory>/<key>/docker.sock`.
Do not mount the host Docker socket in the sandbox.

For sandbox `a`, mount `/run/dood/a` at `/dood` in `agent-a`.
In `agent-a`, set `DOCKER_HOST` to `unix:///dood/docker.sock`.

### Parent container

Set `sandboxes.<key>.parent` to the name or ID of the parent container.
The default value is the sandbox key.
dood uses `parent` only to find the bind mounts of the parent container.

### Shared paths

In `sandboxes.<key>.share`, list the bind mount destinations inside the parent container.
The default value is `[]`.
An empty list prevents child containers from using the bind mounts of the parent container.

If the parent container has the bind mount `/srv/project:/work`, set `share` to `[/work]`.
A child container can then use `-v /work/src:/app` to mount the host directory `/srv/project/src` at `/app`.
The source directory must already exist.
If the parent mount is read-only, add `:ro` to the child mount.

## Configuration changes

Start dood with `./dood config.yaml`.
dood reads the configuration only at startup.
For each assigned grant, dood stores the ID of each target container.
If a grant target is missing, dood exits before it opens any sockets.

A replacement container has a new ID even if its name stays the same.
If `targets` contains the old ID, replace it with the new ID.
After a configuration change or a grant target replacement, restart dood.
If only a container in `manage` changes, dood uses the new ID automatically.
