# r6route

A self-hosted game accelerator, similar in idea to GearUP / ExitLag: a **Go client for Windows**
grabs Rainbow Six Siege's UDP traffic and sends it through **your own relay server (Rust)**.
Each packet is copied over several routes at once, and the first copy to arrive is used.

```
 █▀█ █▄▄ █▀█ █▀█ █ █ ▀█▀ █▀▀
 █▀▄ █▄█ █▀▄ █▄█ █▄█  █  ██▄
```

```
                      path 0  ─────────────▶  :7000 ┐
 RainbowSix.exe       path 1  ─────────────▶  :7001 │                      ┌───────────────┐
   │ UDP              path 2  ─ ─ ─ ✖          :7002 ├─▶ r6route-server ──▶ │ R6 game server│
   ▼                  path 3  ─────────────▶  :7003 ┘   (dedup + NAT)  ◀── └───────────────┘
 WinDivert ─▶ r6route.exe ◀═══ every reply also comes back over the best paths ═══
   ▲   (dedup, inject)
   └── replies are injected as if they came straight from the game server
```

## What it actually does (and what it can't)

Be realistic about what to expect. A relay **can't beat the speed of light**. It helps when:

* **Your ISP routes badly** to the game's data center (detours, overloaded peering). A relay near the
  data center with good peering can take a shorter, cleaner path. This is the only way any booster
  *lowers* ping, and it only works if the relay is well placed.
* **You have packet loss or jitter** anywhere on the way. This is where r6route is strongest:
  every packet goes out over 2-4 independent routes and the first copy wins. A loss on one route
  usually costs nothing.

If your direct route is already clean, the relay adds a little latency (the detour through it).
Put the relay in the **same city or cloud region as the R6 data center** you play on, and compare
the in-game ping with and without it.

Measured with the included network simulator (`r6sim`). Every path had 3% bursty loss,
15 ms delay and 8 ms exponential jitter, and one path was 3× worse. Fake game stream: 64 packets/s.

| redundancy | game packet loss | avg RTT | p99 RTT | jitter |
|---|---|---|---|---|
| x1 (plain relay)      | **7.55 %** | 46.4 ms | 77.1 ms | 10.9 ms |
| x2 (default)          | **0.26 %** | 39.8 ms | 58.7 ms | 6.5 ms |
| x3                    | **0.00 %** | 37.1 ms | 50.6 ms | 4.5 ms |

Failover: when the fastest path died mid-stream, the game lost **0** packets. When the relay process
itself was restarted, the client re-handshook within about 30 ms of the relay coming back.

> ⚠️ **Anti-cheat:** r6route captures packets with [WinDivert](https://reqrypt.org/windivert.html),
> a signed open-source driver that many networking tools use. It does not touch the game process
> or its memory. Commercial boosters are explicitly whitelisted by anti-cheat vendors, though, and
> this project is not. Nobody can guarantee BattlEye will never flag or block it. Use at your own risk.

## The latency hacks

**Routing / loss / jitter**
* **Multipath with ECMP diversity.** Each path is a distinct UDP 5-tuple (different local *and*
  relay port). ISP load balancers hash on the 5-tuple, so paths often take different physical links.
* **Packet duplication, first copy wins.** Both directions. A 1024-packet sliding-window bitmap
  drops duplicates.
* **Live path scoring:** `srtt + 2·jitter + 500·loss`, probed 20×/s per path. The best `dup` paths
  carry traffic, with hysteresis so the set doesn't flap. A dead path is replaced within about 1 s,
  and while that happens the duplicate copies carry the traffic.
* **Multi-NIC bonding** (`"bind": ["192.168.1.20", "192.168.43.7"]`): spread paths over
  Ethernet + Wi-Fi + phone tethering and survive one of them hiccupping.
* **Open NAT on the relay:** each game socket keeps one fixed relay port (endpoint-independent
  mapping, so the game server always sees a stable address) and replies are accepted from any
  address (full cone, like "Open NAT"). Use `--restricted-nat` for address-restricted filtering.
* **Squads on one relay (hairpin):** when you and a friend both use the same relay, the game sees
  each of you at the relay's address and tries to reach the other one there. The client tunnels those
  packets too, and the relay hands them straight to the other player's session instead of sending
  them to its own public IP (which most cloud networks drop). This needs an updated client **and** relay.
* **No address change mid-connection:** while the game runs, every outbound UDP packet is classified
  by its source port. A new port gets a synchronous lookup in the system UDP table, so even the
  first packet of a new game socket goes through the relay.
* **Instant recovery:** a restarted or expired relay answers with RESET and the client
  re-handshakes right away (no timeout wait).
* **Automatic relay selection:** with several relays in the config, the client probes all of them
  and picks the fastest.

**Client (Windows)**
* **No Go netpoller on the hot path:** every path socket is a raw *blocking* Winsock socket with a
  dedicated OS thread parked in `WSARecv`. That removes the IOCP to goroutine handoff on every packet.
* **MMCSS "Games" task at CRITICAL priority** for those threads (falls back to `TIME_CRITICAL`),
  `HIGH_PRIORITY_CLASS` for the process.
* **0.5 ms kernel timer resolution** (`NtSetTimerResolution`) and **EcoQoS / power throttling
  disabled**, so Windows never parks the relay threads on efficiency cores or lowers their clocks.
* **Zero-copy injection:** replies are received with 28 bytes of headroom, so the IPv4/UDP header
  is written in front of the payload in place and handed straight to WinDivert.
* `SIO_UDP_CONNRESET` disabled (fixes the classic Windows UDP "connection reset" stall), 1 MB
  socket buffers, DSCP EF marking.
* `r6route optimize` installs Windows QoS policies (DSCP 46) for r6route and the game, so routers
  with WMM/QoS put this traffic first in the queue.
* Short WinDivert queue time (250 ms): stale game packets are dropped instead of delivered late.

**Server (Linux)**
* A single-threaded, lock-free `mio` event loop. No cross-thread handoffs and no allocations per packet.
* **Zero-copy downstream:** game replies are received straight into the buffer behind the space
  reserved for the tunnel header.
* `--busy-poll` (spin instead of sleeping in epoll) plus `SO_BUSY_POLL`, `--realtime`
  (`SCHED_FIFO` + `mlockall`), `--cpu N` pinning.
* `SO_PRIORITY 6`, DSCP EF, forced 4 MB socket buffers, sysctl profile in `deploy/99-r6route.conf`.
* Keyed BLAKE3 packet authentication (8-byte tag, about 200 ns/packet). Only clients with the key
  can use your relay, and private/LAN destinations are blocked by default.

## Quick start

### 1. Relay server (any Linux VPS near the game's data center)

From a GitHub release (`r6route-server-linux-amd64.tar.gz`):

```bash
tar xzf r6route-server-linux-amd64.tar.gz
```

```bash
sudo ./install.sh
```

It installs a systemd service, applies the sysctl profile, generates a key and prints it along with
the relay address. Open **UDP 7000-7003** in your cloud firewall / security group.

To run it by hand instead:

```bash
r6route-server keygen
```

```bash
R6ROUTE_KEY=<key> r6route-server --ports 7000,7001,7002,7003 --busy-poll --realtime
```

Run `r6route-server --help` to see every option.

### 2. Client (Windows)

1. Download `r6route-windows-amd64.zip` from the Actions artifacts or a release and unzip it.
2. Double-click `r6route.exe`. On first start it asks for the relay address and key, tests them and
   saves `r6route.json`. It then asks for admin rights, which WinDivert needs.
3. Start Rainbow Six Siege **after** r6route (a match that is already running can't be moved to the
   relay). The event log shows every game flow being sent through the relay and the first reply
   coming back.

Keys: `+` / `-` change the redundancy live, `q` quits.

Other commands:

```
r6route ping                  benchmark all relays in r6route.json
r6route setup                 re-run the setup wizard
r6route optimize [--revert]   DSCP/QoS policies (admin)
r6route --plain               log lines instead of the dashboard
r6route --forward 127.0.0.1:9000=1.2.3.4:27015   portable mode for any app/OS (no driver)
```

### Configuration (`r6route.json`)

| key | default | meaning |
|---|---|---|
| `servers` | – | relays `{name, addr}`; the fastest one is picked automatically |
| `key` | – | shared secret from `r6route-server keygen` |
| `paths` | 4 | parallel UDP paths (1-8) |
| `dup` | 2 | copies of every packet. 2 is the sweet spot; 3-4 for bad Wi-Fi or 4G |
| `bind` | `[]` | local IPv4s to spread paths over (multi-NIC) |
| `processes` | R6 exes | executables whose UDP traffic is accelerated |
| `ping_interval_ms` | 50 | probe rate per path |
| `high_priority` / `timer_resolution` | true | Windows scheduling tweaks |
| `discord_presence` | true | show r6route's status as Discord Rich Presence (`--no-discord` turns it off for one run) |
| `discord_app_id` | built in | Discord application id used for the presence |

### Discord Rich Presence

While Discord is running, your profile shows what r6route is doing, for example
**Boosting Rainbow Six Siege · via Frankfurt · 23 ms · x2**, with the elapsed time. It shows the
relay's name, never its address. If Discord isn't open, r6route checks again every 30 s and
otherwise ignores it.

Discord needs an application to show a presence. Create one at
<https://discord.com/developers/applications> (its name is what appears after "Playing"), then either
set the repository variable `DISCORD_APP_ID` to its Application ID so CI builds it in, or put it in
`discord_app_id` in `r6route.json`. If neither is set, the presence is turned off.

Bandwidth: R6 uses roughly 100-300 kbit/s, so even ×4 redundancy is under about 1.2 Mbit/s.

## Building

```bash
cd server
```

```bash
cargo build --release
```

```bash
cd client
```

```bash
GOOS=windows GOARCH=amd64 go build -o r6route.exe .
```

Plain builds load `WinDivert.dll` + `WinDivert64.sys` from next to the exe. CI downloads the official
WinDivert 2.2.2 release (checksum pinned) and embeds it with `-tags windivert_embed` to produce a
single-file exe. See `.github/workflows/build.yml`. Every push builds the Windows zip and the Linux
server (amd64 + arm64). Pushing a `v*` tag publishes a GitHub release.

### Testing without Windows or a game

`client/cmd/r6sim` simulates the whole chain on one Linux box: a fake game server, a fake 64 Hz game
client, and a bad-network proxy with per-path loss, bursts, delay and jitter:

```bash
r6route-server --key k --allow-private --ports 17000,17001 --advertise-ports 17100,17101 &
```

```bash
r6sim echo --listen 127.0.0.1:19000 &
```

```bash
r6sim proxy --map 17100=127.0.0.1:17000,17101=127.0.0.1:17001 --loss 3 --delay 15ms --jitter 8ms &
```

```bash
r6route --server 127.0.0.1:17100 --key k --forward 127.0.0.1:18000=127.0.0.1:19000 --dup 2 &
```

```bash
r6sim game --target 127.0.0.1:18000 --rate 64 --duration 15s
```

## Protocol

UDP, little-endian, every packet authenticated with a truncated keyed BLAKE3 tag. The layout table
is in [`server/src/proto.rs`](server/src/proto.rs). Rust and Go share test vectors so they can't drift.

* `HELLO`/`WELCOME`: PSK-authenticated handshake. Gives a session id, a per-session key derived from
  both nonces, and the relay's port list.
* `DATA`: 24-byte header (session, path, active-path mask, copy count, sequence, game port, remote
  ip:port) + payload + tag.
* `PING`/`PONG`: per-path RTT probes. The pong also carries the relay's view of upstream loss and
  of the packets rescued by duplicates.
* `PROBE`: session-less authenticated ping, used for relay selection and `r6route ping`.
* `RESET`: the relay doesn't know this session (restart or timeout), so the client re-handshakes.

## Third-party

WinDivert (bundled in the Windows build) is LGPLv3 / GPLv2. Its license ships in the zip, and a
`WinDivert.dll`/`WinDivert64.sys` placed next to `r6route.exe` takes precedence over the embedded
copy.
