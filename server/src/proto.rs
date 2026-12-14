//! Wire protocol shared with the Go client (`client/internal/proto`).
//!
//! All integers are little-endian. IPv4 addresses are carried as the raw 4
//! network-order bytes. Every packet except RESET ends in an 8 byte truncated
//! keyed BLAKE3 tag over all preceding bytes.
//!
//! ```text
//! HELLO     c->s  [1][path][ver u16][cnonce 16][unix_ms u64][rsv 2]           tag(psk)      = 38
//! WELCOME   s->c  [2][path][sid u64][cnonce 16][snonce 16][nports][ports 8xu16] tag(psk)    = 67
//! DATA      both  [3][path][sid u64][mask][copies][seq u32][gport u16][ip 4][port u16] payload tag(sk)
//! PING      c->s  [4][path][sid u64][mask][0][pseq u32][cts u64]               tag(sk)      = 32
//! PONG      s->c  [5][path][sid u64][0][0][pseq u32][cts u64][prx u64][uniq u64][saved u64][lost u64] tag(sk) = 64
//! CLOSE     c->s  [6][path][sid u64][0][0]                                    tag(sk)      = 20
//! RESET     s->c  [7][path][sid u64]                                           (no tag)     = 10
//! PROBE     c->s  [8][0][nonce u64]                                            tag(psk)     = 18
//! PROBE_ACK s->c  [9][0][nonce u64][sessions u16][rsv u16]                     tag(psk)     = 22
//! ```
//!
//! DATA ip 0.0.0.0 means "the relay itself": another player on this relay,
//! reached at one of its game-side ports (hairpin, see server.rs).

pub const VERSION: u16 = 1;
pub const TAG: usize = 8;
pub const MAX_PATHS: usize = 8;
pub const MAX_PORTS: usize = 8;

pub const T_HELLO: u8 = 1;
pub const T_WELCOME: u8 = 2;
pub const T_DATA: u8 = 3;
pub const T_PING: u8 = 4;
pub const T_PONG: u8 = 5;
pub const T_CLOSE: u8 = 6;
pub const T_RESET: u8 = 7;
pub const T_PROBE: u8 = 8;
pub const T_PROBE_ACK: u8 = 9;

pub const HELLO_LEN: usize = 38;
pub const WELCOME_LEN: usize = 67;
pub const DATA_HDR: usize = 24;
pub const PING_LEN: usize = 32;
pub const PONG_LEN: usize = 64;
pub const CLOSE_LEN: usize = 20;
pub const RESET_LEN: usize = 10;
pub const PROBE_LEN: usize = 18;
pub const PROBE_ACK_LEN: usize = 22;

pub type Key = [u8; 32];

/// Derive the pre-shared key from the user supplied secret string.
pub fn derive_psk(secret: &str) -> Key {
    blake3::derive_key("r6route v1 psk", secret.as_bytes())
}

/// Derive the per-session key once both nonces are known.
pub fn derive_session_key(psk: &Key, cnonce: &[u8; 16], snonce: &[u8; 16], sid: u64) -> Key {
    let mut m = [0u8; 32 + 16 + 16 + 8];
    m[..32].copy_from_slice(psk);
    m[32..48].copy_from_slice(cnonce);
    m[48..64].copy_from_slice(snonce);
    m[64..72].copy_from_slice(&sid.to_le_bytes());
    blake3::derive_key("r6route v1 session", &m)
}

#[inline(always)]
pub fn tag(key: &Key, msg: &[u8]) -> [u8; TAG] {
    let h = blake3::keyed_hash(key, msg);
    let mut t = [0u8; TAG];
    t.copy_from_slice(&h.as_bytes()[..TAG]);
    t
}

/// Write the tag for `pkt[..len-TAG]` into the last TAG bytes of `pkt`.
#[inline(always)]
pub fn seal(key: &Key, pkt: &mut [u8]) {
    let n = pkt.len() - TAG;
    let t = tag(key, &pkt[..n]);
    pkt[n..].copy_from_slice(&t);
}

/// Constant time verification of the trailing tag.
#[inline(always)]
pub fn open(key: &Key, pkt: &[u8]) -> bool {
    if pkt.len() < TAG {
        return false;
    }
    let n = pkt.len() - TAG;
    let t = tag(key, &pkt[..n]);
    let mut d = 0u8;
    for i in 0..TAG {
        d |= t[i] ^ pkt[n + i];
    }
    d == 0
}

#[inline(always)]
pub fn u16le(b: &[u8], o: usize) -> u16 {
    u16::from_le_bytes([b[o], b[o + 1]])
}
#[inline(always)]
pub fn u32le(b: &[u8], o: usize) -> u32 {
    u32::from_le_bytes([b[o], b[o + 1], b[o + 2], b[o + 3]])
}
#[inline(always)]
pub fn u64le(b: &[u8], o: usize) -> u64 {
    let mut a = [0u8; 8];
    a.copy_from_slice(&b[o..o + 8]);
    u64::from_le_bytes(a)
}
#[inline(always)]
pub fn put16(b: &mut [u8], o: usize, v: u16) {
    b[o..o + 2].copy_from_slice(&v.to_le_bytes());
}
#[inline(always)]
pub fn put32(b: &mut [u8], o: usize, v: u32) {
    b[o..o + 4].copy_from_slice(&v.to_le_bytes());
}
#[inline(always)]
pub fn put64(b: &mut [u8], o: usize, v: u64) {
    b[o..o + 8].copy_from_slice(&v.to_le_bytes());
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Cross-language test vectors; the Go side asserts the same values.
    #[test]
    fn vectors() {
        let psk = derive_psk("correct horse battery staple");
        let sk = derive_session_key(&psk, &[1u8; 16], &[2u8; 16], 0x0102030405060708);
        let t = tag(&sk, b"r6route");
        println!("psk={:02x?}", &psk[..8]);
        println!("sk={:02x?}", &sk[..8]);
        println!("tag={:02x?}", t);
        assert_eq!(hex(&psk[..8]), "1c3107834a7f1a28");
        assert_eq!(hex(&sk[..8]), "8c907e59457a62d3");
        assert_eq!(hex(&t), "3439c05e47af78cc");
    }

    fn hex(b: &[u8]) -> String {
        b.iter().map(|x| format!("{:02x}", x)).collect()
    }
}
