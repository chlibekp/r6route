//! Single threaded, lock free relay event loop.
//!
//! Client side: N listen sockets (one per port). A client opens several
//! "paths" (distinct UDP 5-tuples, usually spread over the ports) so ISP ECMP
//! hashing routes them differently; every packet is duplicated over the best
//! paths and the first copy to arrive wins.
//!
//! Game side: one upstream socket per (session, game local port), i.e.
//! endpoint-independent NAT mapping: the game server always sees the same
//! relay ip:port for a given game socket, exactly like a normal home router.
//!
//! Hairpin: two players on the same relay (e.g. a squad) see each other at
//! the relay's own address. A client marks such packets with destination
//! 0.0.0.0:<relay port>; they are handed straight to the session owning that
//! upstream port instead of being sent to our own public IP (which cloud 1:1
//! NAT usually drops). The receiving client reads 0.0.0.0 as "the relay".

use crate::proto::*;
use crate::tune::{udp_socket, SockOpts};
use crate::window::{Verdict, Window};
use mio::net::UdpSocket;
use mio::{Events, Interest, Poll, Token};
use std::collections::HashMap;
use std::hash::{BuildHasherDefault, Hasher};
use std::io::{self, ErrorKind};
use std::net::{Ipv4Addr, SocketAddr, SocketAddrV4};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

const UP_BASE: usize = 1 << 20;
/// Busy polling stops after this long without any packet.
const BUSY_IDLE: Duration = Duration::from_secs(2);
const PATH_ALIVE: Duration = Duration::from_secs(3);
const MAX_UPSTREAMS_PER_SESSION: usize = 32;
const MAX_ALLOWED_REMOTES: usize = 64;

pub struct Config {
    pub listen: Vec<SocketAddr>,
    pub advertise_ports: Vec<u16>,
    pub psk: Key,
    pub upstream_bind: Ipv4Addr,
    pub busy_poll: bool,
    pub busy_poll_us: u32,
    pub sock_buf: usize,
    pub max_sessions: usize,
    pub session_timeout: Duration,
    pub allow_private: bool,
    pub full_cone: bool,
    pub stats_every: Duration,
}

/// Session ids are random 64 bit values: no need to hash them again.
#[derive(Default)]
struct IdHasher(u64);
impl Hasher for IdHasher {
    fn finish(&self) -> u64 {
        self.0
    }
    fn write(&mut self, _: &[u8]) {
        unreachable!()
    }
    fn write_u64(&mut self, n: u64) {
        self.0 = n;
    }
}
type IdMap<V> = HashMap<u64, V, BuildHasherDefault<IdHasher>>;

#[derive(Clone, Copy)]
struct Path {
    listener: usize,
    addr: SocketAddr,
    last_seen: Instant,
    last_ping: u32,
    ping_rx: u64,
}

struct Session {
    key: Key,
    cnonce: [u8; 16],
    snonce: [u8; 16],
    paths: [Option<Path>; MAX_PATHS],
    active_mask: u8,
    up: Window,
    down_seq: u32,
    upstreams: Vec<(u16, usize)>,
    last_seen: Instant,
    created: Instant,
    peer: SocketAddr,
    up_pkts: u64,
    up_bytes: u64,
    down_pkts: u64,
    down_bytes: u64,
}

struct Upstream {
    sock: UdpSocket,
    port: u16,
    sid: u64,
    game_port: u16,
    allowed: Vec<u32>,
    last_used: Instant,
}

struct Listener {
    sock: UdpSocket,
    port: u16,
}

pub struct Relay {
    cfg: Config,
    poll: Poll,
    listeners: Vec<Listener>,
    sessions: IdMap<Session>,
    ups: Vec<Option<Upstream>>,
    free: Vec<usize>,
    /// local port of each upstream socket -> slot (for hairpin delivery)
    by_port: HashMap<u16, usize>,
    opts: SockOpts,
    ports: Vec<u16>,
    // global counters for the periodic stats line
    g_up: u64,
    g_down: u64,
}

impl Relay {
    pub fn new(cfg: Config) -> io::Result<Relay> {
        let poll = Poll::new()?;
        let opts = SockOpts {
            buf_bytes: cfg.sock_buf,
            busy_poll_us: if cfg.busy_poll { cfg.busy_poll_us } else { 0 },
            tos: crate::tune::TOS_EF,
        };
        let mut listeners = Vec::new();
        for (i, a) in cfg.listen.iter().enumerate() {
            let std = udp_socket(*a, &opts)?;
            let port = std.local_addr()?.port();
            let mut sock = UdpSocket::from_std(std);
            poll.registry().register(&mut sock, Token(i), Interest::READABLE)?;
            listeners.push(Listener { sock, port });
        }
        let ports = if cfg.advertise_ports.is_empty() {
            listeners.iter().map(|l| l.port).take(MAX_PORTS).collect()
        } else {
            cfg.advertise_ports.iter().copied().take(MAX_PORTS).collect()
        };
        Ok(Relay {
            cfg,
            poll,
            listeners,
            sessions: IdMap::default(),
            ups: Vec::new(),
            free: Vec::new(),
            by_port: HashMap::new(),
            opts,
            ports,
            g_up: 0,
            g_down: 0,
        })
    }

    pub fn ports(&self) -> &[u16] {
        &self.ports
    }

    pub fn run(&mut self) -> io::Result<()> {
        let mut events = Events::with_capacity(256);
        // One shared buffer: big enough for any UDP datagram plus our header.
        let mut buf = vec![0u8; 65536 + DATA_HDR + TAG];
        let mut next_house = Instant::now() + Duration::from_secs(1);
        let mut next_stats = Instant::now() + self.cfg.stats_every;
        // Adaptive busy polling: spin only while a client is connected and
        // packets are flowing; otherwise sleep in epoll like any idle daemon.
        let mut last_rx = Instant::now().checked_sub(BUSY_IDLE).unwrap_or_else(Instant::now);
        let mut spinning = false;
        loop {
            let hot = self.cfg.busy_poll
                && !self.sessions.is_empty()
                && last_rx.elapsed() < BUSY_IDLE;
            if hot != spinning {
                spinning = hot;
                if hot {
                    log!("busy-poll on ({} session(s) active)", self.sessions.len());
                } else if self.cfg.busy_poll {
                    log!("busy-poll paused (idle), sleeping in epoll");
                }
            }
            let timeout = if hot {
                Some(Duration::ZERO)
            } else {
                Some(Duration::from_millis(200))
            };
            if let Err(e) = self.poll.poll(&mut events, timeout) {
                if e.kind() == ErrorKind::Interrupted {
                    continue;
                }
                return Err(e);
            }
            if events.is_empty() {
                if hot {
                    std::hint::spin_loop();
                }
            } else {
                let now = Instant::now();
                last_rx = now;
                for ev in events.iter() {
                    let t = ev.token().0;
                    if t < UP_BASE {
                        self.drain_listener(t, &mut buf, now);
                    } else {
                        self.drain_upstream(t - UP_BASE, &mut buf, now);
                    }
                }
            }
            let now = Instant::now();
            if now >= next_house {
                next_house = now + Duration::from_secs(1);
                self.housekeeping(now);
            }
            if now >= next_stats {
                let secs = self.cfg.stats_every.as_secs_f64();
                if !self.sessions.is_empty() || self.g_up > 0 {
                    log!(
                        "stats: sessions={} upstreams={} up={:.0}pps down={:.0}pps",
                        self.sessions.len(),
                        self.ups.iter().filter(|u| u.is_some()).count(),
                        self.g_up as f64 / secs,
                        self.g_down as f64 / secs
                    );
                }
                self.g_up = 0;
                self.g_down = 0;
                next_stats = now + self.cfg.stats_every;
            }
        }
    }

    // ------------------------------------------------------------------ client side

    fn drain_listener(&mut self, li: usize, buf: &mut [u8], now: Instant) {
        loop {
            let (n, from) = match self.listeners[li].sock.recv_from(buf) {
                Ok(v) => v,
                Err(e) if e.kind() == ErrorKind::WouldBlock => return,
                Err(e) if e.kind() == ErrorKind::Interrupted => continue,
                Err(_) => continue, // ICMP errors etc.; never stall the loop
            };
            if n < 2 {
                continue;
            }
            match buf[0] {
                T_DATA => self.on_data(li, &mut buf[..n], from, now),
                T_PING => self.on_ping(li, &mut buf[..n], from, now),
                T_HELLO => self.on_hello(li, &buf[..n], from, now),
                T_PROBE => self.on_probe(li, &buf[..n], from),
                T_CLOSE => self.on_close(&buf[..n]),
                _ => {}
            }
        }
    }

    fn send_reset(&self, li: usize, path: u8, sid: u64, to: SocketAddr) {
        let mut r = [0u8; RESET_LEN];
        r[0] = T_RESET;
        r[1] = path;
        put64(&mut r, 2, sid);
        let _ = self.listeners[li].sock.send_to(&r, to);
    }

    fn on_data(&mut self, li: usize, pkt: &mut [u8], from: SocketAddr, now: Instant) {
        if pkt.len() < DATA_HDR + TAG {
            return;
        }
        let sid = u64le(pkt, 2);
        let path = pkt[1] as usize;
        let Some(s) = self.sessions.get_mut(&sid) else {
            self.send_reset(li, pkt[1], sid, from);
            return;
        };
        if path >= MAX_PATHS || !open(&s.key, pkt) {
            return;
        }
        s.last_seen = now;
        s.active_mask = pkt[10];
        let seq = u32le(pkt, 12);
        match s.up.check(seq, pkt[11]) {
            Verdict::New => {}
            _ => {
                if let Some(p) = s.paths[path].as_mut() {
                    if p.addr == from {
                        p.last_seen = now;
                    }
                }
                return;
            }
        }
        // Fresh packet: (re)learn this path's address (handles NAT rebinding).
        let p = s.paths[path].get_or_insert(Path {
            listener: li,
            addr: from,
            last_seen: now,
            last_ping: 0,
            ping_rx: 0,
        });
        p.listener = li;
        p.addr = from;
        p.last_seen = now;

        let game_port = u16le(pkt, 16);
        let ip = Ipv4Addr::new(pkt[18], pkt[19], pkt[20], pkt[21]);
        let port = u16le(pkt, 22);
        let hairpin = ip.is_unspecified();
        if !hairpin && !self.cfg.allow_private && !is_public(ip) {
            return;
        }
        let payload_end = pkt.len() - TAG;
        s.up_pkts += 1;
        s.up_bytes += (payload_end - DATA_HDR) as u64;
        self.g_up += 1;

        // find or create the upstream socket for this game port
        let slot = match s.upstreams.iter().find(|(gp, _)| *gp == game_port) {
            Some(&(_, slot)) => slot,
            None => {
                if s.upstreams.len() >= MAX_UPSTREAMS_PER_SESSION {
                    return;
                }
                match create_upstream(
                    &self.poll,
                    &mut self.ups,
                    &mut self.free,
                    &mut self.by_port,
                    &self.opts,
                    self.cfg.upstream_bind,
                    sid,
                    game_port,
                    now,
                ) {
                    Ok(slot) => {
                        s.upstreams.push((game_port, slot));
                        if let Some(u) = self.ups[slot].as_ref() {
                            log!(
                                "session {:016x}: game port {} mapped to relay port {} (first dst {}:{})",
                                sid,
                                game_port,
                                u.port,
                                ip,
                                port
                            );
                        }
                        slot
                    }
                    Err(e) => {
                        log!("upstream socket failed: {}", e);
                        return;
                    }
                }
            }
        };
        let Some(up) = self.ups[slot].as_mut() else { return };
        up.last_used = now;
        let ipn = u32::from(ip);
        if !up.allowed.contains(&ipn) {
            if up.allowed.len() >= MAX_ALLOWED_REMOTES {
                up.allowed.remove(0);
            }
            up.allowed.push(ipn);
        }
        // Another player on this relay: deliver it to the session that owns
        // the destination port, as if it had arrived from the internet.
        let peer = if hairpin { self.by_port.get(&port).copied() } else { None };
        let Some(dst) = peer else {
            // Not another player: a real destination. "The relay itself" on
            // a port we don't own only makes sense in local tests.
            let to = match (hairpin, self.cfg.allow_private) {
                (false, _) => ip,
                (true, true) => Ipv4Addr::LOCALHOST,
                (true, false) => return,
            };
            let _ = up
                .sock
                .send_to(&pkt[DATA_HDR..payload_end], SocketAddr::V4(SocketAddrV4::new(to, port)));
            return;
        };
        let src_port = up.port;
        let Some(to) = self.ups[dst].as_mut() else { return };
        if !self.cfg.full_cone && !to.allowed.contains(&0) {
            return;
        }
        to.last_used = now;
        let n = payload_end - DATA_HDR;
        self.send_down(dst, SocketAddrV4::new(Ipv4Addr::UNSPECIFIED, src_port), pkt, n, now);
    }

    fn on_ping(&mut self, li: usize, pkt: &mut [u8], from: SocketAddr, now: Instant) {
        if pkt.len() != PING_LEN {
            return;
        }
        let sid = u64le(pkt, 2);
        let path = pkt[1] as usize;
        let Some(s) = self.sessions.get_mut(&sid) else {
            self.send_reset(li, pkt[1], sid, from);
            return;
        };
        if path >= MAX_PATHS || !open(&s.key, pkt) {
            return;
        }
        s.last_seen = now;
        s.active_mask = pkt[10];
        let pseq = u32le(pkt, 12);
        let cts = u64le(pkt, 16);
        let p = s.paths[path].get_or_insert(Path {
            listener: li,
            addr: from,
            last_seen: now,
            last_ping: pseq.wrapping_sub(1),
            ping_rx: 0,
        });
        if (pseq.wrapping_sub(p.last_ping) as i32) > 0 {
            p.last_ping = pseq;
            p.listener = li;
            p.addr = from;
        }
        p.last_seen = now;
        p.ping_rx += 1;
        let prx = p.ping_rx;

        let mut r = [0u8; PONG_LEN];
        r[0] = T_PONG;
        r[1] = path as u8;
        put64(&mut r, 2, sid);
        put32(&mut r, 12, pseq);
        put64(&mut r, 16, cts);
        put64(&mut r, 24, prx);
        put64(&mut r, 32, s.up.unique);
        put64(&mut r, 40, s.up.saved);
        put64(&mut r, 48, s.up.lost);
        seal(&s.key, &mut r);
        let _ = self.listeners[li].sock.send_to(&r, from);
    }

    fn on_hello(&mut self, li: usize, pkt: &[u8], from: SocketAddr, now: Instant) {
        if pkt.len() != HELLO_LEN || !open(&self.cfg.psk, pkt) {
            return;
        }
        let path = pkt[1] as usize;
        if path >= MAX_PATHS || u16le(pkt, 2) != VERSION {
            return;
        }
        let ts = u64le(pkt, 20) as i64;
        let wall = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|d| d.as_millis() as i64)
            .unwrap_or(0);
        if (wall - ts).abs() > 120_000 {
            log!("hello from {} rejected: clock skew {} ms", from, wall - ts);
            return;
        }
        let mut cnonce = [0u8; 16];
        cnonce.copy_from_slice(&pkt[4..20]);

        // Idempotent: retransmitted HELLOs get the same session back.
        let existing = self
            .sessions
            .iter()
            .find(|(_, s)| s.cnonce == cnonce)
            .map(|(id, _)| *id);
        let sid = match existing {
            Some(id) => id,
            None => {
                if self.sessions.len() >= self.cfg.max_sessions {
                    log!("hello from {} rejected: session limit", from);
                    return;
                }
                let mut sid = 0u64;
                while sid == 0 || self.sessions.contains_key(&sid) {
                    sid = rand_u64();
                }
                let mut snonce = [0u8; 16];
                getrandom::getrandom(&mut snonce).expect("rng");
                let key = derive_session_key(&self.cfg.psk, &cnonce, &snonce, sid);
                self.sessions.insert(
                    sid,
                    Session {
                        key,
                        cnonce,
                        snonce,
                        paths: [None; MAX_PATHS],
                        active_mask: 0xff,
                        up: Window::new(),
                        down_seq: 0,
                        upstreams: Vec::new(),
                        last_seen: now,
                        created: now,
                        peer: from,
                        up_pkts: 0,
                        up_bytes: 0,
                        down_pkts: 0,
                        down_bytes: 0,
                    },
                );
                log!("session {:016x} opened by {}", sid, from);
                sid
            }
        };
        let s = self.sessions.get_mut(&sid).unwrap();
        s.last_seen = now;
        s.paths[path] = Some(Path {
            listener: li,
            addr: from,
            last_seen: now,
            last_ping: 0,
            ping_rx: 0,
        });
        let mut w = [0u8; WELCOME_LEN];
        w[0] = T_WELCOME;
        w[1] = path as u8;
        put64(&mut w, 2, sid);
        w[10..26].copy_from_slice(&cnonce);
        w[26..42].copy_from_slice(&s.snonce);
        w[42] = self.ports.len() as u8;
        for (i, p) in self.ports.iter().enumerate() {
            put16(&mut w, 43 + i * 2, *p);
        }
        seal(&self.cfg.psk, &mut w);
        let _ = self.listeners[li].sock.send_to(&w, from);
    }

    fn on_probe(&mut self, li: usize, pkt: &[u8], from: SocketAddr) {
        if pkt.len() != PROBE_LEN || !open(&self.cfg.psk, pkt) {
            return;
        }
        let mut r = [0u8; PROBE_ACK_LEN];
        r[0] = T_PROBE_ACK;
        r[2..10].copy_from_slice(&pkt[2..10]);
        put16(&mut r, 10, self.sessions.len().min(u16::MAX as usize) as u16);
        seal(&self.cfg.psk, &mut r);
        let _ = self.listeners[li].sock.send_to(&r, from);
    }

    fn on_close(&mut self, pkt: &[u8]) {
        if pkt.len() != CLOSE_LEN {
            return;
        }
        let sid = u64le(pkt, 2);
        let ok = match self.sessions.get(&sid) {
            Some(s) => open(&s.key, pkt),
            None => false,
        };
        if ok {
            self.remove_session(sid, "closed by client");
        }
    }

    // ------------------------------------------------------------------ game side

    fn drain_upstream(&mut self, slot: usize, buf: &mut [u8], now: Instant) {
        let cap = buf.len() - TAG;
        loop {
            let Some(up) = self.ups.get_mut(slot).and_then(|u| u.as_mut()) else { return };
            // Zero copy: receive straight behind the space reserved for our header.
            let (n, from) = match up.sock.recv_from(&mut buf[DATA_HDR..cap]) {
                Ok(v) => v,
                Err(e) if e.kind() == ErrorKind::WouldBlock => return,
                Err(e) if e.kind() == ErrorKind::Interrupted => continue,
                Err(_) => continue,
            };
            let SocketAddr::V4(from) = from else { continue };
            let ipn = u32::from(*from.ip());
            if !self.cfg.full_cone && !up.allowed.contains(&ipn) {
                continue; // address restricted filtering
            }
            up.last_used = now;
            self.send_down(slot, from, buf, n, now);
        }
    }

    /// Sends a game datagram for upstream `slot` to its client. The payload
    /// (n bytes) is at buf[DATA_HDR..]; the header and tag are written around it.
    fn send_down(&mut self, slot: usize, from: SocketAddrV4, buf: &mut [u8], n: usize, now: Instant) {
        let Some(up) = self.ups[slot].as_ref() else { return };
        let (sid, game_port) = (up.sid, up.game_port);
        let Some(s) = self.sessions.get_mut(&sid) else { return };
        // choose the paths: client's active mask, alive ones only
        let mut targets = [0usize; MAX_PATHS];
        let mut nt = 0;
        for (i, p) in s.paths.iter().enumerate() {
            if let Some(p) = p {
                if s.active_mask & (1 << i) != 0 && now.duration_since(p.last_seen) < PATH_ALIVE {
                    targets[nt] = i;
                    nt += 1;
                }
            }
        }
        if nt == 0 {
            // nothing in the mask is alive: flood every path we know about
            for (i, p) in s.paths.iter().enumerate() {
                if p.is_some() {
                    targets[nt] = i;
                    nt += 1;
                }
            }
        }
        if nt == 0 {
            return;
        }
        s.down_seq = s.down_seq.wrapping_add(1);
        let total = DATA_HDR + n + TAG;
        buf[0] = T_DATA;
        put64(buf, 2, sid);
        buf[10] = 0;
        buf[11] = nt as u8;
        put32(buf, 12, s.down_seq);
        put16(buf, 16, game_port);
        buf[18..22].copy_from_slice(&from.ip().octets());
        put16(buf, 22, from.port());
        s.down_pkts += 1;
        s.down_bytes += n as u64;
        self.g_down += 1;
        for &pi in &targets[..nt] {
            let p = s.paths[pi].unwrap();
            buf[1] = pi as u8;
            seal(&s.key, &mut buf[..total]);
            let _ = self.listeners[p.listener].sock.send_to(&buf[..total], p.addr);
        }
    }

    // ------------------------------------------------------------------ maintenance

    fn housekeeping(&mut self, now: Instant) {
        let timeout = self.cfg.session_timeout;
        let dead: Vec<u64> = self
            .sessions
            .iter()
            .filter(|(_, s)| now.duration_since(s.last_seen) > timeout)
            .map(|(id, _)| *id)
            .collect();
        for sid in dead {
            self.remove_session(sid, "timed out");
        }
        // drop idle game sockets (5 min) so long sessions don't accumulate them
        let mut idle = Vec::new();
        for (slot, u) in self.ups.iter().enumerate() {
            if let Some(u) = u {
                if now.duration_since(u.last_used) > Duration::from_secs(300) {
                    idle.push((u.sid, slot));
                }
            }
        }
        for (sid, slot) in idle {
            if let Some(s) = self.sessions.get_mut(&sid) {
                s.upstreams.retain(|(_, sl)| *sl != slot);
            }
            self.drop_upstream(slot);
        }
    }

    fn drop_upstream(&mut self, slot: usize) {
        if let Some(mut u) = self.ups[slot].take() {
            let _ = self.poll.registry().deregister(&mut u.sock);
            if self.by_port.get(&u.port) == Some(&slot) {
                self.by_port.remove(&u.port);
            }
            self.free.push(slot);
        }
    }

    fn remove_session(&mut self, sid: u64, why: &str) {
        if let Some(s) = self.sessions.remove(&sid) {
            for (_, slot) in &s.upstreams {
                self.drop_upstream(*slot);
            }
            log!(
                "session {:016x} ({}) {} after {:.0}s: up {} pkts/{} KiB, down {} pkts/{} KiB, up-loss {} absorbed {} dups {}",
                sid,
                s.peer,
                why,
                s.created.elapsed().as_secs_f64(),
                s.up_pkts,
                s.up_bytes / 1024,
                s.down_pkts,
                s.down_bytes / 1024,
                s.up.lost,
                s.up.saved,
                s.up.dups
            );
        }
    }
}

#[allow(clippy::too_many_arguments)]
fn create_upstream(
    poll: &Poll,
    ups: &mut Vec<Option<Upstream>>,
    free: &mut Vec<usize>,
    by_port: &mut HashMap<u16, usize>,
    opts: &SockOpts,
    bind: Ipv4Addr,
    sid: u64,
    game_port: u16,
    now: Instant,
) -> io::Result<usize> {
    let std = udp_socket(SocketAddr::V4(SocketAddrV4::new(bind, 0)), opts)?;
    let port = std.local_addr()?.port();
    let mut sock = UdpSocket::from_std(std);
    let slot = match free.pop() {
        Some(s) => s,
        None => {
            ups.push(None);
            ups.len() - 1
        }
    };
    poll.registry()
        .register(&mut sock, Token(UP_BASE + slot), Interest::READABLE)?;
    by_port.insert(port, slot);
    ups[slot] = Some(Upstream {
        sock,
        port,
        sid,
        game_port,
        allowed: Vec::new(),
        last_used: now,
    });
    Ok(slot)
}

fn is_public(ip: Ipv4Addr) -> bool {
    !(ip.is_private()
        || ip.is_loopback()
        || ip.is_link_local()
        || ip.is_multicast()
        || ip.is_broadcast()
        || ip.is_unspecified()
        || ip.octets()[0] == 0
        || (ip.octets()[0] == 100 && (ip.octets()[1] & 0xc0) == 64)) // CGNAT
}

fn rand_u64() -> u64 {
    let mut b = [0u8; 8];
    getrandom::getrandom(&mut b).expect("rng");
    u64::from_le_bytes(b)
}

