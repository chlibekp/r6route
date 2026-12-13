//! OS level latency tweaks. Everything here is best effort: failures are
//! reported but never fatal.

use socket2::{Domain, Protocol, Socket, Type};
use std::io;
use std::net::SocketAddr;

/// DSCP EF (46) << 2: "expedited forwarding", honoured by many routers/ISPs.
pub const TOS_EF: u32 = 0xB8;

pub struct SockOpts {
    pub buf_bytes: usize,
    pub busy_poll_us: u32,
    pub tos: u32,
}

/// Create a non-blocking UDP socket tuned for low latency.
pub fn udp_socket(bind: SocketAddr, o: &SockOpts) -> io::Result<std::net::UdpSocket> {
    let domain = if bind.is_ipv4() { Domain::IPV4 } else { Domain::IPV6 };
    let s = Socket::new(domain, Type::DGRAM, Some(Protocol::UDP))?;
    s.set_nonblocking(true)?;
    // Big buffers so bursts (e.g. round start) never get dropped in the kernel.
    force_buf(&s, o.buf_bytes);
    if bind.is_ipv4() {
        let _ = s.set_tos(o.tos);
    }
    #[cfg(target_os = "linux")]
    unsafe {
        let fd = std::os::fd::AsRawFd::as_raw_fd(&s);
        // SO_PRIORITY 6 => highest non-admin qdisc band (pfifo_fast band 0).
        let prio: libc::c_int = 6;
        libc::setsockopt(
            fd,
            libc::SOL_SOCKET,
            libc::SO_PRIORITY,
            &prio as *const _ as *const libc::c_void,
            std::mem::size_of_val(&prio) as libc::socklen_t,
        );
        if o.busy_poll_us > 0 {
            // SO_BUSY_POLL: spin in the driver instead of waiting for an IRQ.
            let v: libc::c_int = o.busy_poll_us as libc::c_int;
            libc::setsockopt(
                fd,
                libc::SOL_SOCKET,
                libc::SO_BUSY_POLL,
                &v as *const _ as *const libc::c_void,
                std::mem::size_of_val(&v) as libc::socklen_t,
            );
        }
    }
    s.bind(&bind.into())?;
    Ok(s.into())
}

fn force_buf(s: &Socket, bytes: usize) {
    #[cfg(target_os = "linux")]
    unsafe {
        // *BUFFORCE ignores net.core.[rw]mem_max when we run as root.
        let fd = std::os::fd::AsRawFd::as_raw_fd(s);
        let v: libc::c_int = bytes as libc::c_int;
        let sz = std::mem::size_of_val(&v) as libc::socklen_t;
        let p = &v as *const _ as *const libc::c_void;
        if libc::setsockopt(fd, libc::SOL_SOCKET, libc::SO_RCVBUFFORCE, p, sz) != 0 {
            let _ = s.set_recv_buffer_size(bytes);
        }
        if libc::setsockopt(fd, libc::SOL_SOCKET, libc::SO_SNDBUFFORCE, p, sz) != 0 {
            let _ = s.set_send_buffer_size(bytes);
        }
        return;
    }
    #[allow(unreachable_code)]
    {
        let _ = s.set_recv_buffer_size(bytes);
        let _ = s.set_send_buffer_size(bytes);
    }
}

/// Pin the relay thread to one CPU (keeps caches hot, avoids migrations).
pub fn pin_cpu(cpu: usize) -> Result<(), String> {
    #[cfg(target_os = "linux")]
    unsafe {
        let mut set: libc::cpu_set_t = std::mem::zeroed();
        libc::CPU_SET(cpu, &mut set);
        if libc::sched_setaffinity(0, std::mem::size_of::<libc::cpu_set_t>(), &set) != 0 {
            return Err(io::Error::last_os_error().to_string());
        }
        return Ok(());
    }
    #[allow(unreachable_code)]
    {
        let _ = cpu;
        Err("cpu pinning is only supported on Linux".into())
    }
}

/// SCHED_FIFO + mlockall: the relay thread preempts everything else and never
/// page faults.
pub fn realtime(prio: i32) -> Result<(), String> {
    #[cfg(target_os = "linux")]
    unsafe {
        // zeroed + field set: musl's sched_param has extra (SCHED_SPORADIC) fields
        let mut p: libc::sched_param = std::mem::zeroed();
        p.sched_priority = prio;
        if libc::sched_setscheduler(0, libc::SCHED_FIFO, &p) != 0 {
            return Err(format!("SCHED_FIFO: {}", io::Error::last_os_error()));
        }
        if libc::mlockall(libc::MCL_CURRENT | libc::MCL_FUTURE) != 0 {
            return Err(format!("mlockall: {}", io::Error::last_os_error()));
        }
        return Ok(());
    }
    #[allow(unreachable_code)]
    {
        let _ = prio;
        Err("realtime scheduling is only supported on Linux".into())
    }
}
