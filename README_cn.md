# Paperproxy
[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Flayou233%2FZBProxy.svg?type=small)](https://app.fossa.com/projects/git%2Bgithub.com%2Flayou233%2FZBProxy?ref=badge_small)
[![Go Reference](https://pkg.go.dev/badge/github.com/layou233/zbproxy/v3.svg)](https://pkg.go.dev/github.com/layou233/zbproxy/v3)
[![Go Report Card](https://goreportcard.com/badge/github.com/layou233/zbproxy/v3)](https://goreportcard.com/report/github.com/layou233/zbproxy/v3)

[**English**](README.md) | **简体中文**

**[单实例上手指南](docs/single-instance.zh-CN.md)** · [双端口 SS / SOCKS5 示例](examples/single-instance.json)

一个进程可管理多个监听端口。每个入口独立选择上游与代理出口，支持固定、轮询和测速优选。设置 `ZBPROXY_WEB_TOKEN` 后访问 [本机控制台](http://127.0.0.1:8080/)，即可管理线路、比较 DNS 结果、测量 Minecraft 状态并查看 MTR。

🚀 一个简单、快速、高性能的多用途 TCP 中继，主要为搭建 Hypixel 加速 IP 而开发。

一键搭建Minecraft加速IP软件，作者[B站@贴吧蜡油](https://space.bilibili.com/404017926 "点我前往空间")。

在手机底部的「GeoIP」页，可一键下载、更新 DB-IP 国家库或城市库，查询 IPv4 / IPv6 归属地并检查访问规则。也可继续加载服务器已有的 MMDB。见[使用说明](docs/single-instance.zh-CN.md#geoip-与手机管理)。

## Feature Highlights

- [x] ☝ 一键部署
- [x] 🐳 Docker Compose 一键部署和 GHCR 自动发布
- [x] 🖥️ Token 保护的 WebUI、用户管理和实时统计
- [x] 📋 高可自定义的配置
- [x] 🔌 在 Linux 上使用 `splice(2)` 进行零拷贝转发, 以及其它两种转发模式
- [x] 👮 在 IP 和 Minecraft 玩家名 上启用黑/白名单 (访问控制)
- [x] 🔄 配置文件热重载 列表 和 Minecraft MOTD
- [x] 📦 定制的轻量高性能 Minecraft 网络协议框架
- [x] 💻 干净且多彩的日志输出，易于跟踪每一个连接
- [x] 🔮 多平台和 CPU 架构支持
- 以及更多...

## 当前能力

### 用户名白名单和多白名单

Minecraft 出站服务的 `NameAccess` 提供玩家用户名访问控制。`Mode` 可以设为
`allow`、`block` 或留空。`ListTags` 可以引用 `Lists` 中的多个命名列表，默认使用并集。
设置 `Match` 为 `all` 后会改为交集匹配。`LowerCase` 会同时规范化请求和列表内容，适合
不区分大小写的用户名白名单。配置文件支持热重载，修改列表后无需重启进程。

下面的片段允许 `staff` 或 `vip` 中的玩家进入 Hypixel 出站服务。

```json
{
    "Lists": {
        "staff": ["Alice", "Bob"],
        "vip": ["Carol", "Dave"]
    },
    "Outbounds": [
        {
            "Name": "Hypixel-out",
            "TargetAddress": "mc.hypixel.net",
            "TargetPort": 25565,
            "Minecraft": {
                "NameAccess": {
                    "Mode": "allow",
                    "ListTags": ["staff", "vip"],
                    "Match": "any",
                    "LowerCase": true
                }
            }
        }
    ]
}
```

IP 白名单和主机名访问控制也使用同一套命名列表机制。`Match: "all"` 可以用于需要同时
通过多个名单的场景。访问控制拒绝时，Minecraft 客户端会收到可读的踢出原因。
需要按客户端 UUID 控制时，可在 Minecraft 出站中使用同样结构的 `UUIDAccess`。
面板用户的启用 UUID 会自动同步到命名列表 `user-uuids`，可用
`UUIDAccess.ListTags: ["user-uuids"]` 引用。

### 加速和资源控制

- 未启用实时计量时，Linux 和 Android 的兼容 TCP 转发优先走内核快速路径。开启面板后按写入更新长连接流量。
- `RelayBufferSize` 可以按服务或出站设置中继缓冲区，默认 16 KiB，最大 4 MiB。
- `TCPNoDelay`、TCP Fast Open、MPTCP、TCP 拥塞控制、TCP 保活、SO_MARK 和指定出口地址
  都可以通过 `SocketOptions` 配置。
- `MaxConnections` 可以限制单个监听服务的并发连接数，避免突发流量耗尽资源。
- 支持原生 Shadowsocks、SOCKS4、SOCKS4a、带可选认证的 SOCKS5、PROXY protocol、高级配置 SRV 解析、Minecraft MOTD 和配置热重载。

## Docker 一键部署

仓库中的 Dockerfile 使用当前源码构建，不会在构建时重新拉取远程仓库。首次启动可以直接执行：

```bash
mkdir -p data
docker compose up -d --build
docker compose logs -f paperproxy
```

配置文件位于 `./data/ZBProxy.json`，Linux Compose 使用 host network，公网 TCP 端口为 `25560`。也可以只使用已经发布的
GHCR 镜像：

```bash
docker pull ghcr.io/sunakier/paperproxy:latest
docker run -d --name paperproxy --restart unless-stopped \
  --network host \
  -e ZBPROXY_CONFIG=/data/ZBProxy.json \
  -e ZBPROXY_LISTEN_PORT=25560 \
  -v "$PWD/data:/data" \
  ghcr.io/sunakier/paperproxy:latest
```

推送到 `main`、`dev-next` 或 `v*` 标签时，GitHub Actions 会自动构建 `linux/amd64` 和
`linux/arm64` 镜像并发布到 `ghcr.io/<owner>/<repo>`。默认分支会附带 `latest` 标签，版本
标签会附带对应的语义化版本标签。

## WebUI 管理面板

在 `ZBProxy.json` 中启用面板。Token 至少需要 16 个字节，建议使用随机字符串，面板默认只
监听 `127.0.0.1`。通过 SSH 隧道访问时无需把管理端口暴露到公网。

```json
{
    "WebUI": {
        "Enabled": true,
        "Listen": "127.0.0.1:8080",
        "Token": "replace-with-a-long-random-token",
        "DataDir": "data"
    }
}
```

打开 `/` 后输入 Token 即可查看实时连接数、上下行速率、复制次数、活动与历史连接及各线路汇总。复制次数不代表网络包数。
仓库的 Linux Compose 使用 host 网络，可保留回环监听。桥接网络部署请单独配置端口映射与访问范围。
WebUI 当前提供 HTTP，不负责 TLS 终止，公网部署应放在 HTTPS 反向代理之后。
用户页面可以实时新建、停用和删除用户。每个用户会获得独立的管理 ID 和 UUID，并保存到
`DataDir/users.json`。启用的用户会自动同步到名称白名单列表 `users`，出站配置可以使用
`NameAccess.ListTags: ["users"]` 接入。

流量记录以 JSONL 追加写入 `DataDir/traffic.jsonl`。面板 API 包括 `/api/users`、
`/api/stats`、`/api/stats/stream`、`/api/records` 和 `POST /api/reload`，所有管理接口都
要求 Bearer Token。

`GET/PUT /api/access` 可以在线修改公网 IP 策略。`allow` 和 `block` 支持单个 IP 与 CIDR
网段，`allowCountries` 和 `blockCountries` 使用 ISO 国家代码。配置 GeoLite2 Country 数据库
路径后，可以设置 `allowCountries: ["CN"]` 只允许中国地区。拒绝的 IP 在 TCP 接入阶段直接
关闭，不读取 Minecraft 握手，也不会响应 MOTD。静态服务的 `IPAccess.ListTags` 同样支持
CIDR 内容。

只允许中国地区的策略示例：

```json
{
    "mode": "allow",
    "match": "any",
    "allowCountries": ["CN"],
    "geoIpDatabase": "/data/GeoLite2-Country.mmdb"
}
```

管理面板隧道示例：

```bash
ssh -N -L 8080:127.0.0.1:8080 root@host-196
```

## Minecraft 协议边界

当前实现会接受现代 Login Start 中的 UUID，支持握手的 Transfer intent，并将后续数据透明
转发到目标服务器。它不会像 Velocity 那样做协议版本转换，也不会伪造 Mojang 在线认证或
后端身份转发。需要 Velocity Modern Forwarding 时，仍应使用兼容的 Paper 配置和共享密钥，
可参考 [PaperMC 的 Velocity forwarding 文档](https://docs.papermc.io/velocity/player-information-forwarding/)。

#### **[加入 Telegram 群](https://t.me/launium)** 
#### **[文档 (开发中)](https://launium.com/doc/ZBProxy)**

## 本程序可以做什么？
在大多数情况下，你可以使用Nginx的```proxy_pass```来中转Minecraft数据。 
完整代码如下:
```
stream {
    server {
        listen 25565;
        proxy_pass TARGET_SERVER_ADDRESS;
    }
}
```
但从2020年开始，Hypixel会验证玩家的登录地址.
如果你没有从Hypixel官方地址```mc.hypixel.net:25565```登录, 你将无法加入游戏.
最初的方法是通过修改```hosts```文件来欺骗服务器.  
但这对于很多玩家来说太复杂了. 
我们研究了它的工作原理, 在技术层面通过修改客户端发送的数据, 成功地绕过了检测.
这项研究的成果就是你现在看到的 ZBProxy.  
对于玩家来说,**直接**输入代理服务器地址便可以加入游戏.

**在最新版本，你甚至可以修改加速IP的图标和MOTD**

## 它安全吗?
完全不需要担心隐私问题，我们的代码是完全开源的，所以你可以自由检查是否有后门。

## 如何使用？
完整的文档已迁移至
https://launium.com/doc/ZBProxy

## 鸣谢
[![JetBrains logo.](https://resources.jetbrains.com/storage/products/company/brand/logos/jetbrains.svg)](https://jb.gg/OpenSource)  
使用 JetBrains IDE 开发。

## 许可证
[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Flayou233%2FZBProxy.svg?type=large)](https://app.fossa.com/projects/git%2Bgithub.com%2Flayou233%2FZBProxy?ref=badge_large)
