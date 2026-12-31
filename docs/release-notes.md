# 发布与版本说明

> 2027-01-01 · 对应 workflow `.github/workflows/docker.yml`、仓库根 `VERSION` 文件

## 1. 版本单一来源：`VERSION`

- 仓库根目录的 `VERSION` 文件只有一行 semver（例如 `0.4.0`），是**唯一**版本来源。
- `cmd/lantern/main.go` 的 `var version = "dev"` 只是未注入时的回退值；Go 侧不改版本号。
- 前端不硬编码版本：设置页从 `/api/health` 或 `/api/system` 的 `version` 字段读取。
- webhook 投递的 `User-Agent: LANtern/<version>` 也来自同一变量。

### 注入方式

Dockerfile 的 `go-build` 阶段：

```dockerfile
ARG VERSION=
ARG GIT_SHA=
COPY VERSION ./VERSION
RUN ... go build -trimpath -ldflags="-s -w -X 'main.version=${v}[+${GIT_SHA}]'" ...
```

- `VERSION` 未传 build-arg 时读取 `VERSION` 文件内容（本地 `docker build` / `docker compose build` 无需任何参数）。
- 传了 `GIT_SHA` 时版本号为 `<VERSION>+<GIT_SHA>`，否则就是裸 `<VERSION>`。
- Makefile 的 `make build` 同样读取 `VERSION` 文件并注入（不带 sha）。

| 构建方式 | 实际版本字符串 |
|---|---|
| GitHub Actions（main push / `v*` tag / `workflow_dispatch`） | `0.4.0+<完整 40 位 commit sha>` |
| 本地 `docker build .`、`docker compose build`、`docker compose up -d --build` | `0.4.0` |
| `make build`（本地二进制） | `0.4.0` |
| 裸 `go build ./cmd/lantern` | `dev` |

`/api/health` 与 `/api/system`（别名 `/api/status`）的 `version` 字段即上述字符串。

## 2. 镜像与标签

镜像：`ghcr.io/dovics/lantern`（公开仓库、公开 GHCR 包，可直接匿名拉取，无需 `docker login`）。

`.github/workflows/docker.yml` 使用 `docker/metadata-action` 生成：

| 标签 | 何时产生 | 示例 |
|---|---|---|
| `latest` | 默认分支（`main`）推送/手动触发 | `ghcr.io/dovics/lantern:latest` |
| `<VERSION>` | 每次构建（`type=raw,value=<VERSION 文件>`） | `ghcr.io/dovics/lantern:0.4.0` |
| `X.Y.Z`（裸 semver） | 推送 `vX.Y.Z` tag（`type=match,pattern=v(.*),group=1`） | tag `v0.4.0` → `0.4.0` |
| `<完整 40 位 sha>` | 每次构建（`type=sha,format=long,prefix=`） | `ghcr.io/dovics/lantern:3f2a...9c`（无 `sha-` 前缀） |

对应关系：镜像 tag `<完整 sha>` ↔ 该镜像 `/api/health` 报告的 `version == <VERSION>+<完整 sha>`；镜像 tag `<VERSION>` ↔ 版本前缀 `<VERSION>`。totoro-panel / feedwise 习惯的 `sha-<short>` 风格未采用，lantern 用完整 sha 与版本后缀一一对应（`docker-compose.yml` / localserver compose 可 pin `LANTERN_IMAGE_TAG=<VERSION>` 或完整 sha）。

## 3. Workflow（`.github/workflows/docker.yml`）

触发：`push` 到 `main`、`push` tag `v*`、`workflow_dispatch`。权限：`contents: read`、`packages: write`。同一 ref 并发时取消旧构建。

步骤：

1. `actions/checkout@v4`；`actions/setup-go@v5`（读 `go.mod`，Go 1.25）；`actions/setup-node@v4`（Node 23，缓存 npm）。
2. `go vet ./...`。
3. `go test ./...`：仅纯单元测试。依赖 `CAP_NET_RAW`/host 网络/真实 LAN 的测试在 `//go:build integration` 之后（`internal/scanner/integration_test.go`、`internal/upnp/integration_test.go`），默认 `go test ./...` 不包含它们，在 ubuntu-latest runner 上可直接通过（无特权需求）。本地同样如此，未削弱任何测试。
4. `cd web && npm ci --no-audit --no-fund && npm run build`：验证前端类型检查与构建（`tsc -b && vite build && sync-embed`）。
5. 读取 `VERSION` 文件到 `steps.version.outputs.VERSION`。
6. 若 ref 是 `refs/tags/v*`：校验 tag `v<X>` 的 `<X>` 必须等于 `VERSION`，否则失败（提示 bump 其一并重新打 tag），避免镜像 tag 与 `/api/health` 静默不一致。
7. `docker/setup-buildx-action@v3` → `docker/login-action@v3`（`ghcr.io`、`github.actor`、`secrets.GITHUB_TOKEN`）。
8. `docker/metadata-action@v5` 生成 tags/labels（见上表）。
9. `docker/build-push-action@v6`：`context: .`、`file: Dockerfile`、`platforms: linux/amd64`、`push: ${{ github.event_name != 'pull_request' }}`、`cache-from: type=gha`、`cache-to: type=gha,mode=max`、`build-args: VERSION=<VERSION> / GIT_SHA=${{ github.sha }}`。
10. 冒烟测试：用 `docker run -d -p 18099:18099` 起刚推送的 `<sha>` 镜像（不授予 `NET_RAW`、不用 host 网络，故自动进入降级模式；同时关闭 UPnP/Tailscale/各后台轮询避免外网请求），轮询 `GET /api/health` 直到 200，并用 `sed` 提取 `version` 校验等于 `<VERSION>+<github.sha>`；失败打印日志并非零退出。

不需要配置任何仓库 secrets：workflow 级 `GITHUB_TOKEN` 足够推送 GHCR（同 totoro-panel / feedwise）。首次推送后若组织/仓库启用了包访问策略，可能需要在 GitHub 上确认 `dovics/lantern` 包已关联到仓库（Settings → Packages / 包页面 → Connect repository）。

## 4. 发布流程

```bash
# 1) 改 VERSION 并提交到 main
echo 0.4.1 > VERSION
git commit -am "release: v0.4.1"
git push origin main

# 2) 打 tag（必须等于 VERSION）并推送
git tag v0.4.1
git push origin v0.4.1
```

推送后在 GitHub Actions 页面等待 `Build and publish image` 成功，即可得到：

- `ghcr.io/dovics/lantern:0.4.1`（与 `VERSION` 相同）
- `ghcr.io/dovics/lantern:v0.4.1` 不会产生（`match` 组只输出裸 semver `0.4.1`）
- `ghcr.io/dovics/lantern:latest`
- `ghcr.io/dovics/lantern:<40 位 commit sha>`

验证（与 CI 冒烟测试一致，公开包可直接拉取）：，用临时端口起容器查 `/api/health` 的 `version`：

```bash
docker run -d --name lantern-verify -p 18099:18099 \
  -e LANTERN_ADDR=:18099 -e LANTERN_DB=/tmp/v.db -e LANTERN_DEGRADED=1 \
  -e LANTERN_UPNP_DISABLED=1 -e LANTERN_TAILSCALE=off \
  ghcr.io/dovics/lantern:0.4.1
curl -s http://127.0.0.1:18099/api/health | sed -n 's/.*"version":"\([^"]*\)".*/\1/p'   # 期望 0.4.1+<40 位 sha>
docker rm -f lantern-verify
```

## 5. 部署

### 本仓库 compose（自洽）

```bash
docker compose pull && docker compose up -d     # 默认拉 ghcr.io/dovics/lantern:${LANTERN_IMAGE_TAG:-0.4.0}
LANTERN_IMAGE_TAG=latest docker compose pull && LANTERN_IMAGE_TAG=latest docker compose up -d
docker compose up -d --build                    # 本地构建仍然可用（构建结果 tag 为 ghcr.io/dovics/lantern:<LANTERN_IMAGE_TAG>）
```

- `image: ghcr.io/dovics/lantern:${LANTERN_IMAGE_TAG:-0.4.0}`：默认固定到当前 `VERSION`，也接受 `latest`、`0.4.0`、完整 sha。
- `build:` 段保留；未显式 `--build` 时 compose 在本地无镜像时会尝试 pull 远端，失败后回退本地构建。
- 保留原有运行约束：`network_mode: host`、`cap_add: [NET_RAW]`、环境变量、`lantern-data:/data`、`/var/run/tailscale:/var/run/tailscale:ro`、`restart: unless-stopped`。
- 注意：`VERSION` 文件更新后要同步更新 `docker-compose.yml` 里的默认 tag（`${LANTERN_IMAGE_TAG:-<VERSION>}`），否则 `docker compose pull` 仍会拉旧版本。

### localserver 接管（后续）

localserver 的 `docker-compose.yaml` 可直接引用 `ghcr.io/dovics/lantern:<tag>`（如 `ghcr.io/dovics/lantern:0.4.0` 或完整 sha）并加 Traefik labels（域名 `lantern.example.com`、容器端口 `18080`），数据卷改为 `${DATA_DIR}/lantern:/data`。注意 LANtern 需要 `network_mode: host` 与 `cap_add: [NET_RAW]`（host 网络模式下 Traefik 位于 bridge 网络，反代到 `host` 网络需主机 IP/`host.docker.internal` 或改为 bridge + 显式能力——接管时由 localserver 侧配置决定）。

## 6. 遗留与注意

- GitHub 仓库与 GHCR 包均为公开：`docker compose pull` 可直接匿名拉取，无需 `docker login ghcr.io`。
- 构建机在海外 CI：Dockerfile `GOPROXY` 默认 `https://goproxy.cn,direct`，GitHub runner 上可能较慢或偶发超时，必要时可在 workflow 中传 `GOPROXY=https://proxy.golang.org,direct`（当前沿用默认，实测由 CI 运行验证）。
- 首次 workflow 运行需在 GitHub 上确认 `packages: write` 生效且包已与仓库关联。
