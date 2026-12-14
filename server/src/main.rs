macro_rules! log {
    ($($arg:tt)*) => {{
        let now = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap_or_default();
        let s = now.as_secs();
        eprintln!(
            "{:02}:{:02}:{:02}.{:03} {}",
            (s / 3600) % 24,
            (s / 60) % 60,
            s % 60,
            now.subsec_millis(),
            format!($($arg)*)
        );
    }};
}

mod proto;
mod server;
mod tune;
mod window;

use clap::{Parser, Subcommand};
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::time::Duration;

#[derive(Parser)]
#[command(
    name = "r6route-server",
    version,
    about = "r6route relay: low latency multipath UDP relay for online games"
)]
struct Cli {
    #[command(subcommand)]
    cmd: Option<Cmd>,

    /// Shared secret (same value as the client's `key`). Generate one with `keygen`.
    #[arg(long, env = "R6ROUTE_KEY", hide_env_values = true)]
    key: Option<String>,

    /// Address to listen on.
    #[arg(long, default_value = "0.0.0.0", env = "R6ROUTE_BIND")]
    bind: IpAddr,

    /// UDP ports to listen on. Several ports give the client more distinct
    /// 5-tuples, i.e. more independent routes through ECMP networks.
    #[arg(long, value_delimiter = ',', default_value = "7000,7001,7002,7003", env = "R6ROUTE_PORTS")]
    ports: Vec<u16>,

    /// Ports announced to clients instead of the listen ports (when the relay
    /// sits behind NAT / port forwarding that maps different external ports).
    #[arg(long, value_delimiter = ',')]
    advertise_ports: Vec<u16>,

    /// Local IPv4 used for game-side (upstream) sockets.
    #[arg(long, default_value = "0.0.0.0")]
    upstream_bind: Ipv4Addr,

    /// Spin instead of sleeping in epoll while a client is connected and traffic
    /// flows (lowest latency, burns one CPU core); idle relays sleep normally.
    #[arg(long)]
    busy_poll: bool,

    /// SO_BUSY_POLL budget in microseconds when --busy-poll is set.
    #[arg(long, default_value_t = 50)]
    busy_poll_us: u32,

    /// Pin the relay thread to this CPU core.
    #[arg(long)]
    cpu: Option<usize>,

    /// Run with SCHED_FIFO real-time priority and locked memory (needs root/CAP_SYS_NICE).
    #[arg(long)]
    realtime: bool,

    /// Socket buffer size in bytes.
    #[arg(long, default_value_t = 4 << 20)]
    sock_buf: usize,

    #[arg(long, default_value_t = 64)]
    max_sessions: usize,

    /// Seconds without traffic before a session is dropped.
    #[arg(long, default_value_t = 30)]
    session_timeout: u64,

    /// Allow relaying to private / loopback destinations (off by default so
    /// the relay can't be used to reach your server's internal network).
    #[arg(long)]
    allow_private: bool,

    /// Only accept game packets from addresses the client already sent to
    /// (address-restricted NAT). Default is full cone ("open NAT"): games do
    /// NAT-type tests and connection handoffs from other server addresses.
    #[arg(long)]
    restricted_nat: bool,

    /// Seconds between stats log lines.
    #[arg(long, default_value_t = 60)]
    stats_every: u64,
}

#[derive(Subcommand)]
enum Cmd {
    /// Print a new random key.
    Keygen,
}

fn main() {
    let cli = Cli::parse();
    if let Some(Cmd::Keygen) = cli.cmd {
        let mut b = [0u8; 24];
        getrandom::getrandom(&mut b).expect("rng");
        let key: String = b.iter().map(|x| format!("{:02x}", x)).collect();
        println!("{}", key);
        return;
    }
    let Some(secret) = cli.key.filter(|k| !k.is_empty()) else {
        eprintln!("error: --key (or R6ROUTE_KEY) is required. Generate one with: r6route-server keygen");
        std::process::exit(2);
    };
    if secret.len() < 12 {
        eprintln!("warning: key is short; use `r6route-server keygen` for a strong one");
    }
    if cli.ports.is_empty() {
        eprintln!("error: need at least one port");
        std::process::exit(2);
    }

    if let Some(cpu) = cli.cpu {
        match tune::pin_cpu(cpu) {
            Ok(()) => log!("pinned to cpu {}", cpu),
            Err(e) => log!("warning: cpu pin failed: {}", e),
        }
    }
    if cli.realtime {
        match tune::realtime(50) {
            Ok(()) => log!("realtime scheduling enabled (SCHED_FIFO 50, mlockall)"),
            Err(e) => log!("warning: realtime failed: {}", e),
        }
    }

    let cfg = server::Config {
        listen: cli.ports.iter().map(|p| SocketAddr::new(cli.bind, *p)).collect(),
        advertise_ports: cli.advertise_ports.clone(),
        psk: proto::derive_psk(&secret),
        upstream_bind: cli.upstream_bind,
        busy_poll: cli.busy_poll,
        busy_poll_us: cli.busy_poll_us,
        sock_buf: cli.sock_buf,
        max_sessions: cli.max_sessions,
        session_timeout: Duration::from_secs(cli.session_timeout),
        allow_private: cli.allow_private,
        full_cone: !cli.restricted_nat,
        stats_every: Duration::from_secs(cli.stats_every.max(1)),
    };
    let mut relay = match server::Relay::new(cfg) {
        Ok(r) => r,
        Err(e) => {
            eprintln!("error: cannot open sockets: {}", e);
            std::process::exit(1);
        }
    };
    log!(
        "r6route relay v{} listening on {} ports {:?}{}",
        env!("CARGO_PKG_VERSION"),
        cli.bind,
        relay.ports(),
        if cli.busy_poll { " (busy-poll)" } else { "" }
    );
    if let Err(e) = relay.run() {
        eprintln!("fatal: {}", e);
        std::process::exit(1);
    }
}
