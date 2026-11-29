<p align="center">
  <img src="assets/icon.svg" alt="TS-Guardian Logo" width="110" height="110" />
</p>

<h1 align="center">TS-Guardian</h1>

<p align="center">
  <a href="https://github.com/boystyle2010/ts-guardian/actions/workflows/ci.yml">
    <img src="https://github.com/boystyle2010/ts-guardian/actions/workflows/ci.yml/badge.svg" alt="CI - Build & Test" />
  </a>
  <a href="https://github.com/boystyle2010/ts-guardian/actions/workflows/update-base.yml">
    <img src="https://github.com/boystyle2010/ts-guardian/actions/workflows/update-base.yml/badge.svg" alt="Auto Update Base Images" />
  </a>
  <a href="https://github.com/boystyle2010/ts-guardian/releases">
    <img src="https://img.shields.io/github/v/release/boystyle2010/ts-guardian?display_name=tag&sort=semver" alt="Latest Release" />
  </a>
  <a href="https://go.dev/">
    <img src="https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white" alt="Go Version" />
  </a>
  <a href="https://github.com/boystyle2010/ts-guardian/pkgs/container/ts-guardian">
    <img src="https://img.shields.io/badge/GHCR-ts--guardian-2496ED?logo=docker&logoColor=white" alt="Container Image" />
  </a>
  <img src="https://img.shields.io/badge/platforms-linux%2Famd64%20%7C%20linux%2Farm64-lightgrey" alt="Platforms" />
</p>


[![CI - Build & Test](https://github.com/boystyle2010/ts-guardian/actions/workflows/ci.yml/badge.svg)](https://github.com/boystyle2010/ts-guardian/actions/workflows/ci.yml)
[![Auto Update Base Images](https://github.com/boystyle2010/ts-guardian/actions/workflows/update-base.yml/badge.svg)](https://github.com/boystyle2010/ts-guardian/actions/workflows/update-base.yml)
[![Latest Release](https://img.shields.io/github/v/release/boystyle2010/ts-guardian?display_name=tag&sort=semver)](https://github.com/boystyle2010/ts-guardian/releases)
[![Go Version](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Container Image](https://img.shields.io/badge/GHCR-ts--guardian-2496ED?logo=docker&logoColor=white)](https://github.com/boystyle2010/ts-guardian/pkgs/container/ts-guardian)
![Platforms](https://img.shields.io/badge/platforms-linux%2Famd64%20%7C%20linux%2Farm64-lightgrey)

**TS-Guardian** is a high-availability, fault-isolated Docker proxy written in Go. It automatically exposes Docker containers to your Tailnet via embedded `tsnet` nodes with zero-config HTTPS, synchronizes public routes with Cloudflare Tunnel/DNS/Access, injects Tailscale WhoIs SSO headers, and saves server resources through automatic container sleep and wake-on-request.

---

## Key Features

* **Fault Isolation (Supervisor – Worker Architecture):** Each proxied container runs inside its own isolated OS worker process (`--mode=worker`). If a single `tsnet` node crashes, only that worker restarts using exponential backoff (`1s` -> `30s`) without affecting any other service.
* **Active – Passive High Availability (HA):** Run two or more `ts-guardian` instances against a shared state volume. An atomic file-based lease elector prevents split-brain, enables 1–2s failover on graceful shutdown, and guarantees automatic takeover after `HA_TTL` (default `6s`) on hard crash.
* **Container Sharding:** Partition workloads across dedicated proxy clusters (e.g., `core`, `media`, `dev`) using `INSTANCE_ID` and `tsguardian.instance`.
* **Auto-Sleep & Wake-on-Request:** Automatically stops idle containers after a configurable timeout while keeping their `.ts.net` nodes online. Incoming HTTP or TCP traffic transparently wakes the target container, waits for the port to become ready, and forwards the request.
* **Tailscale `tsnet` (HTTP/HTTPS & Raw TCP):** Automatic TLS certificates for `.ts.net` domains plus raw TCP passthrough for databases, SSH, or custom protocols.
* **Tailscale WhoIs SSO:** Automatically resolves the Tailscale caller identity and injects `Remote-User`, `Remote-Email`, and `Remote-Name` headers for downstream apps.
* **Automated Cloudflare Sync:** Zero-touch synchronization of **Cloudflare Tunnel Ingress rules**, **Proxied DNS `CNAME` records**, and **Cloudflare Access applications** driven entirely by Docker labels.
* **Embedded Web Dashboard:** Built-in single-page UI (via `go:embed`, zero external CDN dependencies) displaying HA role, active/sleeping nodes, Cloudflare sync status, and one-click **Wake / Sleep / Restart** controls.
* **Zero-Privilege Workers:** Only the Supervisor process communicates with `/var/run/docker.sock`. Workers interact exclusively with the Supervisor over `127.0.0.1`.

---

## Architecture Overview

```text
                       +-------------------------------------------+
                       |       Shared State Volume (/data/state)   |
                       |   (.ha-lease-<instance>.json + tsnet dir) |
                       +---------------------+---------------------+
                                             |
                 +---------------------------+---------------------------+
                 | (ACTIVE - holds lease)                                | (PASSIVE - standby)
     +-----------v-----------+                               +-----------v-----------+
     |    ts-guardian-1      |                               |    ts-guardian-2      |
     |  [Supervisor Process] |                               |  [Supervisor Process] |
     |  - Docker Socket      |                               |  - Monitors HA Lease  |
     |  - Cloudflare Syncer  |                               |  - Ready to take over |
     |  - Dashboard (:8081)  |                               |  - Dashboard (:8081)  |
     +-----+-----------+-----+                               +-----------------------+
           |           |
   +-------v---+   +---v-------+
   | Worker #1 |   | Worker #2 |   (Isolated OS processes, exponential backoff)
   | tsnet node|   | tsnet node|
   +-----+-----+   +-----+-----+
         |               |
         v               v
   [Container A]   [Container B]
```

---

## Quick Start

### 1. Prerequisites
* Docker & Docker Compose
* A reusable (and preferably tagged) Tailscale Auth Key from the [Tailscale Admin Console](https://login.tailscale.com/admin/settings/keys)
* *(Optional)* A Cloudflare Tunnel and API Token if you want automated public exposure

### 2. Configure Environment
```bash
cp .env.example .env
```
Edit `.env` and set your `TS_AUTHKEY` (and optional `CF_*` variables).

### 3. Deploy Active – Passive HA Stack
```bash
docker compose up -d
```

Open the embedded Web Dashboards to verify HA status:
* **Node 1:** `[http://127.0.0.1:8081](http://127.0.0.1:8081)`
* **Node 2:** `[http://127.0.0.1:8082](http://127.0.0.1:8082)`

---

## Configuration

### Environment Variables

| Variable | Default | Required | Description |
| :--- | :--- | :---: | :--- |
| `TS_AUTHKEY` | — | **Yes** | Tailscale auth key used to register `tsnet` nodes. |
| `INSTANCE_ID` | `default` | No | Shard identifier; only manages containers with matching `tsguardian.instance`. |
| `NODE_ID` | `<hostname>-<pid>` | No | Human-readable node identifier shown in logs and Dashboard. |
| `STATE_DIR` | `/data/state` | No | Shared directory storing `tsnet` state and HA lease files. |
| `HA_TTL` | `6s` | No | Lease expiration duration before a Passive node takes over after a hard crash. |
| `HA_RENEW_INTERVAL` | `2s` | No | Heartbeat interval for renewing the Active lease. |
| `DASHBOARD_ADDR` | `:8081` | No | Listen address for the embedded Web Dashboard. Set to `off` to disable. |
| `CF_API_TOKEN` | — | No | Cloudflare API Token (enables Cloudflare sync when set with Account/Tunnel/Zone IDs). |
| `CF_ACCOUNT_ID` | — | No | Cloudflare Account ID. |
| `CF_TUNNEL_ID` | — | No | UUID of the existing Cloudflare Tunnel (`cloudflared`). |
| `CF_ZONE_ID` | — | No | Cloudflare DNS Zone ID for your domain. |
| `CF_DEFAULT_POLICY_ID` | — | No | Default Cloudflare Access Reusable Policy ID when `tsguardian.cf.policy=default`. |

### Docker Labels

Attach these labels to any container you want `ts-guardian` to manage:

| Label | Default | Description |
| :--- | :--- | :--- |
| `tsguardian.enable` | `false` | Set to `"true"` to enable proxying for this container. |
| `tsguardian.name` | Container name | Hostname on your Tailnet (`<name>.<tailnet>.ts.net`). |
| `tsguardian.port` | *(Required)* | Internal container port to forward traffic to. |
| `tsguardian.instance` | `default` | Target shard (`INSTANCE_ID`) responsible for this container. |
| `tsguardian.scheme` | `http` | Internal upstream scheme (`http` or `https`). |
| `tsguardian.protocol` | `http` | Proxy mode: `http` (auto-HTTPS via `tsnet`) or `tcp` (raw TCP passthrough). |
| `tsguardian.auth.whois` | `false` | Set to `"true"` to inject `Remote-User`, `Remote-Email`, and `Remote-Name` headers. |
| `tsguardian.sleep.timeout` | *(Disabled)* | Idle duration before stopping the container (e.g., `10m`, `1h`). |
| `tsguardian.cf.enable` | `false` | Set to `"true"` to sync a Cloudflare Tunnel ingress rule + proxied `CNAME` record. |
| `tsguardian.cf.hostname` | — | Public FQDN to expose via Cloudflare (e.g., `app.example.com`). |
| `tsguardian.cf.access` | `false` | Set to `"true"` to automatically protect the hostname with a Cloudflare Access app. |
| `tsguardian.cf.policy` | `default` | Cloudflare Access Policy ID, or `"default"` to use `CF_DEFAULT_POLICY_ID`. |

### Example Container Configuration

```yaml
services:
  vaultwarden:
    image: vaultwarden/server:latest
    restart: unless-stopped
    labels:
      - "tsguardian.enable=true"
      - "tsguardian.name=vault"
      - "tsguardian.port=80"
      - "tsguardian.instance=core"
      - "tsguardian.auth.whois=true"
      - "tsguardian.sleep.timeout=30m"
      - "tsguardian.cf.enable=true"
      - "tsguardian.cf.hostname=vault.example.com"
      - "tsguardian.cf.access=true"
      - "tsguardian.cf.policy=default"
    networks:
      - proxy-net
```

---

## Cloudflare API Token Permissions

If you enable Cloudflare integration, create a scoped API Token with only the following permissions:

| Scope | Permission | Access |
| :--- | :--- | :--- |
| **Account** | Cloudflare Tunnel | `Edit` |
| **Account** | Access: Apps and Policies | `Edit` |
| **Zone** | DNS | `Edit` |

---

## Endpoints

| Address | Endpoint | Purpose |
| :--- | :--- | :--- |
| `127.0.0.1:8080` | `GET /healthz` | Docker `HEALTHCHECK` endpoint (always `200 OK` on both Active and Passive nodes). |
| `127.0.0.1:8080` | `GET /ha/status` | Local JSON status showing `node_id`, `instance`, `role`, and `cloudflare` flag. |
| `:8081` (`DASHBOARD_ADDR`) | `GET /` | Embedded Web Dashboard UI. |
| `:8081` (`DASHBOARD_ADDR`) | `GET /api/status` | Live JSON snapshot of HA role and all managed workers. |
| `:8081` (`DASHBOARD_ADDR`) | `POST /api/action?action=<action>&id=<cid>` | Trigger manual `wake`, `sleep`, or `restart` for a worker. |

---

## Chaos Testing & Failover Verification

Verify high availability and fault isolation on your host before running production workloads:

1. **Graceful Failover (1–2s):**
   Identify the `ACTIVE` node on the Dashboard (e.g., `ts-guardian-1`) and run:
   ```bash
   docker stop ts-guardian-1
   ```
   `ts-guardian-2` immediately acquires the lease and restores all workers. Starting `ts-guardian-1` again places it into `PASSIVE` standby.

2. **Hard Crash Failover (~6s):**
   Force-kill the active container without graceful shutdown:
   ```bash
   docker kill -s SIGKILL ts-guardian-2
   ```
   Once `HA_TTL` (`6s`) expires, the standby node detects the stale lease, promotes itself to `ACTIVE`, and takes over all `.ts.net` nodes.

3. **Auto-Sleep & Wake-on-Request:**
   Click **Sleep** on `demo-app` from the Dashboard (or wait for `tsguardian.sleep.timeout`), confirm the container stops (`docker ps`), then visit `https://demo-app.<your-tailnet>.ts.net`. The container wakes automatically and serves the request with Tailscale WhoIs headers attached.

---

## Releases & CI/CD

* **CI (`ci.yml`):** Automatically runs `go vet`, `go test -race ./...`, and multi-stage Docker build checks on every push to `main`.
* **Base Image Updates (`update-base.yml`):** Runs daily to pin the latest `golang` and `alpine` tags with exact `sha256` digests in `Dockerfile`.
* **Manual Releases (`release.yml`):** Triggered manually via GitHub Actions (`workflow_dispatch`) with an explicit version input (e.g., `v1.0.0`) to update `CHANGELOG.md`, build & push multi-arch images (`linux/amd64`, `linux/arm64`) to GHCR, and publish a GitHub Release.
