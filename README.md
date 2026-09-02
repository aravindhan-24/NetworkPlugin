# NetworkPlugin

A custom Docker network driver plugin for Linux that creates isolated bridge-based networks, attaches container endpoints with veth pairs, and applies host networking rules such as MASQUERADE, forwarding, DNAT, and optional bandwidth limits.

## Overview

This project implements a Docker libnetwork plugin that exposes the standard `NetworkDriver` API over a Unix domain socket. It is designed to run as a privileged system service and manages:

- bridge creation and teardown
- per-network IP configuration
- endpoint creation and cleanup
- sandbox joins for container connectivity
- NAT/forwarding rules for outbound connectivity
- port mapping and endpoint metadata
- persisted state for network recovery after restarts

## Requirements

- Linux host
- root privileges
- Docker Engine with plugin support
- iptables and bridge utilities available on the host

## Project layout

- `main.go` - starts the plugin service and exposes the Docker socket interface
- `service/service.go` - startup checks, logger setup, and state directory initialization
- `plugin/driver.go` - Docker network driver implementation
- `bandwidth/` - traffic shaping helpers
- `state/` - stored network and endpoint state
- `constants/` - plugin name, socket path, and state directory

## Build

From the `src` directory:

```bash
make build
```

Or install the binary and systemd service:

```bash
make install
```

## Run locally

```bash
sudo ./networkplugin
```

The plugin listens on:

- socket: `/run/docker/plugins/NetworkPlugin.sock`
- state dir: `/var/lib/dockerplugins/NetworkPlugin`

## Docker usage

After the plugin is started, it can be used with Docker as a custom network driver. Example:

```bash
docker network create --driver NetworkPlugin --subnet 10.10.0.0/24 demo-net
```

You can then run containers on that network as usual.

## Service management

Useful commands from the `src` directory:

```bash
make run
make logs
make clean
make test
```

## Notes

- The plugin must be run as root.
- The service depends on Linux networking features and may require `iptables` and interface configuration that your host supports.
- The plugin keeps persistent state so it can restore network and endpoint state after a restart.

## License

This project is provided as-is for local experimentation and custom Docker networking use.