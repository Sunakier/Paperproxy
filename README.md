# Paperproxy
[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Flayou233%2FZBProxy.svg?type=small)](https://app.fossa.com/projects/git%2Bgithub.com%2Flayou233%2FZBProxy?ref=badge_small)
[![Go Reference](https://pkg.go.dev/badge/github.com/layou233/zbproxy/v3.svg)](https://pkg.go.dev/github.com/layou233/zbproxy/v3)
[![Go Report Card](https://goreportcard.com/badge/github.com/layou233/zbproxy/v3)](https://goreportcard.com/report/github.com/layou233/zbproxy/v3)  

**English** | [**简体中文**](README_cn.md)

Run multiple TCP or Minecraft listeners in a single process with a separate upstream list per port. Use native Shadowsocks or authenticated SOCKS5, compare DNS candidates over the chosen egress and pin an IP while keeping the Minecraft hostname. Set `ZBPROXY_WEB_TOKEN` to enable the [local panel](http://127.0.0.1:8080/). See the [two-port example](examples/single-instance.json) and [single-instance guide in Chinese](docs/single-instance.zh-CN.md).

🚀 A simple, fast, high performance multipurpose TCP relay, primarily developed for building Hypixel reverse proxies.

The mobile panel includes one-click [DB-IP Lite](https://db-ip.com/) Country and City downloads, optional monthly updates, local IPv4/IPv6 lookups and a preview of the saved dynamic access policy. Existing Country and City MMDB files can also be loaded from the server.

## Feature Highlights

 - [x] ☝ One click to go
 - [x] 🐳 Docker Compose deployment and automatic GHCR publishing
 - [x] 🖥️ Token-protected WebUI with user management and live statistics
 - [x] 📋 Highly customizable configuration
 - [x] 🔌 TCP zero-copy relay on Linux with `splice(2)`, and 2 more relay modes
 - [x] 👮 Whitelist/Blacklist for IP and Minecraft player name (Access Control)
 - [x] 🔄 Configuration hot reload for lists and Minecraft MOTD
 - [x] 📦 Tailored high performance and lightweight Minecraft network protocol framework
 - [x] 💻 Clean and colorful log outputs, easy to track every connection
 - [x] 🔮 Multiple platforms and architectures
 - And more...

## Current capabilities

### Username allowlists

Minecraft outbounds expose username access control through `NameAccess`. Set `Mode` to `allow`,
`block`, or leave it empty. `ListTags` can reference multiple named lists under `Lists`. The
default `Match` mode is `any`, while `all` requires a name to occur in every selected list.
`LowerCase` normalizes both configured entries and incoming names. List changes are picked up by
the existing configuration hot reload.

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

IP and hostname access controls use the same named-list mechanism. A denied Minecraft login gets a
readable kick message. `UUIDAccess` can use the same structure when a policy needs to match the
client UUID captured from a modern Login Start packet.
Enabled panel users are also mirrored to the `user-uuids` list for
`UUIDAccess.ListTags: ["user-uuids"]`.

### Acceleration and resource controls

- Compatible Linux and Android TCP relays prefer kernel zero-copy when live accounting is off.
  With the panel enabled, incremental writes update byte counters during long sessions.
- `RelayBufferSize` can be set on a service or outbound. The default is 16 KiB and the cap is 4 MiB.
- `TCPNoDelay`, TCP Fast Open, MPTCP, TCP congestion control, keep-alive, `SO_MARK`, and a chosen
  source address are available through `SocketOptions`.
- `MaxConnections` limits concurrent connections per listener.
- SOCKS4, SOCKS4a, SOCKS5, PROXY protocol, SRV lookup, Minecraft MOTD, and config hot reload are
  supported.

## One-click Docker deployment

The Dockerfile builds the checked-out source and stores the configuration in `/data`.

```bash
mkdir -p data
docker compose up -d --build
docker compose logs -f paperproxy
```

The configuration is stored at `./data/ZBProxy.json`. Linux Compose uses host networking and publishes TCP on `25560`. The GHCR image
can also be started directly:

```bash
docker pull ghcr.io/sunakier/paperproxy:latest
docker run -d --name paperproxy --restart unless-stopped \
  --network host \
  -e ZBPROXY_CONFIG=/data/ZBProxy.json \
  -e ZBPROXY_LISTEN_PORT=25560 \
  -v "$PWD/data:/data" \
  ghcr.io/sunakier/paperproxy:latest
```

Pushes to `main`, `dev-next`, and `v*` tags publish `linux/amd64` and `linux/arm64` images to
`ghcr.io/<owner>/<repo>`. The default branch receives the `latest` tag.

## WebUI administration

Enable the panel in `ZBProxy.json`. Tokens must contain at least 16 bytes. Binding it to
`127.0.0.1` is the default, so an SSH tunnel can be used without exposing the management port.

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

The dashboard shows active connections, upload and download rates, relay write counts,
durations, recent records and per-route summaries. Users can be created, disabled, and deleted without restarting the
proxy. Each user receives a management ID and UUID in `DataDir/users.json`. Enabled users are
mirrored to the managed `users` allowlist, which can be used with `NameAccess.ListTags: ["users"]`.
The included Linux Compose file uses host networking, so the panel can stay on loopback.
The WebUI currently serves HTTP and does not terminate TLS, so public deployments should put it
behind an HTTPS reverse proxy.

Traffic records are appended as JSONL in `DataDir/traffic.jsonl`. Management endpoints include
`/api/users`, `/api/stats`, `/api/stats/stream`, `/api/records`, and `POST /api/reload`. All
management endpoints require a Bearer token.

`GET/PUT /api/access` manages the public IP policy. `allow` and `block` accept individual IPs and
CIDR ranges. `allowCountries` and `blockCountries` accept ISO country codes. With a GeoLite2 Country
database configured, `allowCountries: ["CN"]` restricts access to China. Rejected IPs are closed at
TCP accept time before Minecraft handshake sniffing, so they receive no MOTD. Static
`IPAccess.ListTags` entries also accept CIDR ranges.

Example policy for China-only access:

```json
{
    "mode": "allow",
    "match": "any",
    "allowCountries": ["CN"],
    "geoIpDatabase": "/data/GeoLite2-Country.mmdb"
}
```

An SSH tunnel for the default panel listener looks like this:

```bash
ssh -N -L 8080:127.0.0.1:8080 root@host-196
```

The protocol layer accepts the UUID in modern Login Start packets, handles the Transfer intent, and
transparently forwards subsequent packets. It does not translate protocol versions or impersonate
Mojang online authentication. For Velocity Modern Forwarding, configure a compatible Paper backend
and shared secret using the [PaperMC forwarding documentation](https://docs.papermc.io/velocity/player-information-forwarding/).

#### **[Join Official Telegram Group](https://t.me/launium)**  
#### **[Document (W.I.P)](https://launium.com/doc/ZBProxy)**

## What can it do?
In many situations you can use Nginx ```proxy_pass``` to easy relay your Minecraft data.  
The complete code is as follows:

```
stream {
    server {
        listen 25565;
        proxy_pass TARGET_SERVER_ADDRESS;
    }
}
```
But start from 2020, Hypixel set up an authentication of the player login address.  
If you do not log in from their official address as known as ```mc.hypixel.net:25565```, you will not be able to join the game.  
The original method is to cheat the server by modifying the ```hosts``` file.  
But that\'s too complicated for people who don\'t know the principle.  
We studied its working principle, and successfully bypassed the detection by modifying the data sent by client at the technical level.  
The product of the research is what you see now as ZBProxy.  
For players, just enter the address of your proxy server, you can join the game **directly** as usual.

### Is it safe?
There is no need to worry about privacy at all, because the connection to any Minecraft server which requires online verification is fully **encrypted**.  
Our code is completely open source, so you can freely check whether there is a backdoor.

## How to use it?
1. Download the compiled executable file at [Actions page](https://github.com/layou233/ZBProxy/actions "Actions"). Login required.  
2. Run it, and your relay service is now established!  
For Linux system, you may need to give permissions to the executable file in order to solve problems that cannot run or run blocked. Just enter the following command:
```bash
chmod +x PATH_TO_THE_FILE
```
3. Ensure the port **25565** is fully open on the server.
4. Enter your proxy server IP into your Minecraft client, and join it for game!  
    (Since the listening port is **25565**, you don\'t need to input the port number in the client, and the client will complete it automatically)  

Since ZBProxy 3.0, users are allowed to set the listening port and forwarding destination through the automatically generated JSON configuration file, including choosing whether to enable the hostname rewriting function and a series of surprise functions.  
At the first startup, **a JSON configuration file** is **automatically generated**, which contains a preset Hypixel forwarding configuration, so users can still build forwarding services in only one step like old versions, but reasonable use of the configuration file can help users explore more possibilities of ZBProxy. Including but not limited to quickly setting up an ordinary and efficient reverse proxy.  
If you are just new in here, you can view the **[ZBProxy Document](https://launium.com/doc/ZBProxy)** to learn about how to unlock the power of ZBProxy through configuration.

## Are there any other ways to improve my games?
Generally speaking, Linux-based operating environments have more room for optimization.  
ZBProxy supports **Zero Copy** technology on Linux, which can *reduce memory usage **by one time**, save **a lot of** CPU processing, and reduce **network latency***. When users set `Flow` to `auto` or `linux-zerocopy` on their `Service` configuration, this technology will be automatically adopted in due course.  
If you are running ZBProxy on a Linux-based system, you can go to **[ZBProxy Document](https://launium.com/doc/ZBProxy)** to view **tips for optimizing network settings**.

## Thanks
[![JetBrains logo.](https://resources.jetbrains.com/storage/products/company/brand/logos/jetbrains.svg)](https://jb.gg/OpenSource)  
Developed using JetBrains IDEs.

## License
[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Flayou233%2FZBProxy.svg?type=large)](https://app.fossa.com/projects/git%2Bgithub.com%2Flayou233%2FZBProxy?ref=badge_large)
