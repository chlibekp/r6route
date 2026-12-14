package capture

import (
	"net/netip"
	"regexp"
	"strings"
	"testing"
)

func TestBuildFilterGrammar(t *testing.T) {
	checkFilter(t, BuildFilter(nil, nil), nil)
	f := BuildFilter([]uint16{50123, 3074}, []netip.AddrPort{
		netip.MustParseAddrPort("[::ffff:203.0.113.10]:7000"),
		netip.MustParseAddrPort("203.0.113.10:7001"),
		netip.MustParseAddrPort("203.0.113.10:7000"),
		netip.MustParseAddrPort("198.51.100.1:7000"),
	})
	checkFilter(t, f, []string{
		"udp.SrcPort == 50123 or udp.SrcPort == 3074",
		"(ip.DstAddr != 203.0.113.10 or (udp.DstPort != 7000 and udp.DstPort != 7001))",
		"(ip.DstAddr != 198.51.100.1 or (udp.DstPort != 7000))",
	})
}

func checkFilter(t *testing.T, f string, want []string) {
	t.Helper()
	// `not` may only precede a single test, never a parenthesised expression
	if regexp.MustCompile(`(!|\bnot)\s*\(`).MatchString(f) {
		t.Fatalf("negated parenthesis in filter: %s", f)
	}
	if strings.Count(f, "(") != strings.Count(f, ")") {
		t.Fatalf("unbalanced: %s", f)
	}
	for _, want := range append(want, "ip.DstAddr < 224.0.0.0", "udp.DstPort != 53") {
		if !strings.Contains(f, want) {
			t.Fatalf("missing %q in %s", want, f)
		}
	}
	// every test must be FIELD op VAL with a known operator
	tok := regexp.MustCompile(`[a-zA-Z.]+ (==|!=|<|>|<=|>=) [0-9.]+`)
	rest := tok.ReplaceAllString(f, "T")
	rest = regexp.MustCompile(`\b(and|or|outbound|ip|udp)\b|!loopback|[() ]`).ReplaceAllString(rest, "")
	if strings.Trim(rest, "T") != "" {
		t.Fatalf("unexpected tokens %q in %s", rest, f)
	}
}
