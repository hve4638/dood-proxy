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

### General development

The default value of `roles.<name>.create` is `false`.
If the value is `true`, the sandbox can manage its containers, networks, and local named volumes.
It can also inspect, pull, and build images.

### Named containers and Compose projects

The default value of `roles.<name>.manage` is `[]`.
Each entry specifies a container name and a Compose project name.
The containers can be absent at startup.
This role also permits image inspection, pulls, and builds.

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

For a standalone container, use `docker run --name internal-mcp-server IMAGE`.
dood sends the exact name to Docker without a sandbox prefix.
To keep the name restriction, omit `create: true` and `container.create` from all assigned roles.

dood checks the current name for each request.
The agent can read logs, run commands, start, stop, restart, and remove the container.
These permissions also apply to a replacement that the host creates with the same name.
The agent cannot manage a container that belongs to another dood sandbox.

Use the name or the full container ID for subsequent commands.
The output of `docker ps` excludes containers that the host created directly.
To check a host container, use `docker inspect internal-mcp-server`.

For Compose, set the project name explicitly.

```sh
docker compose -p internal-mcp-server up -d --build
docker compose -p internal-mcp-server down
```

dood checks the `com.docker.compose.project` label.
The project can contain multiple services with different names.
dood adds a sandbox prefix to the resource names unless a container has an exact managed name.
The agent can manage project resources that this sandbox created.
Use local named volumes without driver options.

### Automatic restart

`manage` permits a restart policy for the named container or any service in the named Compose project.
For other containers, add `permissions: [container.restart-policy]` to a role with `create: true` or `container.create`.
The `restart` operation only permits a manual restart.

Set `--restart unless-stopped` with `docker run` or `restart: unless-stopped` in a Compose service.
dood checks this permission at creation. It does not permit `docker update`.
Docker restarts the container without a new mount check from dood.
Reloading dood does not change existing restart policies.

### Service secrets and persistent data

Use the top-level `services` map to set host bind mounts for a managed container.
The sandbox must have the service name in `manage`.
The `create` permission alone does not grant access to these mounts.

```yaml
services:
  akasha:
    secrets:
      - /etc/dood/secrets/api_key:/run/secrets/api_key
    volumes:
      - /nas/storage1/akasha/data:/app/data
roles:
  manager:
    manage: [akasha]
```

Use two absolute paths per entry. Put the host path first and the container path second.
Create the source paths before you load the configuration.
Use regular files for `secrets` and directories for `volumes`.
Keep secret files outside writable volumes, shared workspaces, and build contexts.
Keep all mount destinations separate. dood rejects equal or nested destinations that conflict with service mounts.

Run `docker run --name akasha IMAGE` without these mount options.
For Compose, use `akasha` for both the project name and the service key.
Other services in the project do not receive the mounts.

Docker mounts each secret file as read-only. The application must read the file.
The agent can see mount paths in `docker inspect` and can read files with `docker exec`.
Docker mounts each data directory with write access.
Removing a container does not remove this directory. The application can still delete files in it.

After a mount change, reload dood and recreate the container.
A reload cannot change the mounts of an existing container.
Recreate the container if you replace a secret file with a new file.

### External networks

Use `roles.<name>.networks` to permit connections to existing host networks.
The default value is `[]`.
Use exact network names from `docker network ls` on the host.
Do not specify network IDs, built-in networks, or networks owned by a dood sandbox.

```yaml
roles:
  mcp-manager:
    manage: [internal-mcp-server, akasha]
    networks: [shared-bridge]
```

The role must also permit the container operation.
Use `docker run --name akasha --network shared-bridge IMAGE` to create a container.
Use `docker network connect shared-bridge akasha` if this sandbox already created the managed container.
For Compose, set `external: true` and `name: shared-bridge` on the network.

Connected containers can communicate with other services on the network.
Network queries show only the name, ID, driver, and scope of an external network.
dood blocks network removal and disconnection.
Removing a name from the role does not disconnect existing containers.

### Individual permissions

The default value of `roles.<name>.permissions` is `[]`.
Use individual permissions when a role needs only part of the development permissions.
For example, `permissions: [image.inspect, image.pull]` lets the agent prepare images without starting containers.

Use the resource and operation together, as in `volume.create`.

| Resource | Operations |
|---|---|
| `image` | `inspect`, `pull`, `build` |
| `container` | `create`, `inspect`, `list`, `start`, `stop`, `restart`, `restart-policy`, `kill`, `remove`, `rename`, `logs`, `exec`, `attach`, `wait`, `resize` |
| `network` | `create`, `inspect`, `list`, `remove` |
| `volume` | `create`, `inspect`, `list`, `mount`, `remove` |

Container, network, and volume permissions apply only to resources that the sandbox owns.
One CLI command can require several operations.
For example, the Docker CLI can inspect a container before it runs `docker exec`.

### Shared images

The host and all sandboxes share image tags and the build cache.
A pull or a build can replace an existing tag.
The names in `manage` do not restrict image names or build inputs.
Use distinct tags for different projects.

Use the default Docker BuildKit driver.
The build permission lets BuildKit fetch base images and export build results.
dood checks the BuildKit operations but does not inspect the build instructions or export destinations.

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

Run `dood start` to start a transient systemd service.
Use `dood start ./config.yaml` to specify a configuration file.
Run `dood ./config.yaml` to start dood in the foreground.
At startup, dood stores the ID of each assigned grant target.
If a target is missing, dood exits before it opens any sockets.

Run `dood reload` as the user that started the service.
For a foreground process, send `SIGHUP`.
Check the service log for `configuration reloaded` or `reload failed`.
The command returns after it sends the signal.
If the reload fails, all sandboxes keep their previous permissions.

A reload updates roles, sandbox role assignments, `parent`, and `share` for new requests.
You can also add or remove sandboxes.
dood closes the sockets of removed sandboxes.
The other sandboxes keep their socket files, active requests, and open exec sessions.
Run `dood restart` if you change `engine` or `directory`.
A restart replaces the socket files.
If you mount a socket file directly, mount the new file after a restart.

A replacement container has a new ID even if its name stays the same.
If `targets` contains the old ID, replace it with the new ID.
Reload the configuration to update grant target IDs.
If only a container in `manage` changes, dood uses the new ID automatically.
