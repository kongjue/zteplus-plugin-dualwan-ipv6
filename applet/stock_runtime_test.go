package applet

import (
	"slices"
	"strings"
	"testing"
)

// Filtered read-only SR1010 output. The two families had identical rules.
const stockReport = `MainWanLink      : [1] [DEV.IP.IF2]
SecWanLink]      : [1] [DEV.IP.IF3]
IF_ID:         DEV.IP.IF1
IFName:        br0
IF_ID:         DEV.IP.IF2
IFName:        ppp0
IF_ID:         DEV.IP.IF3
IFName:        nbif1`
const stockRules = `10020:	from all oif ppp0 lookup table.DEV.IP.IF2
10022:	from all fwmark 0x2/0xff lookup table.DEV.IP.IF2
10023:	from all fwmark 0x2/0xff lookup table.DEV.IP.IF2 unreachable
10030:	from all oif nbif1 lookup table.DEV.IP.IF3
10032:	from all fwmark 0x3/0xff lookup table.DEV.IP.IF3
10033:	from all fwmark 0x3/0xff lookup table.DEV.IP.IF3 unreachable`

func TestStockRoles(t *testing.T) {
	r := parseRuntime(stockReport, stockReport)
	if !r.MainUp || !r.SecondUp || r.MainIface != "ppp0" || r.SecondIface != "nbif1" {
		t.Fatal(r)
	}
	shuffled := strings.Split(stockRules, "\n")
	slices.Reverse(shuffled)
	other := "from all oif test0 lookup table.DEV.IP.IF5\nfrom all fwmark 0x5/0xff lookup table.DEV.IP.IF5\n"
	for _, sample := range []string{stockRules, other + strings.Join(shuffled, "\n")} {
		w, err := r.resolve(sample, "")
		if err != nil || w.WAN1Iface != "ppp0" || w.WAN2Iface != "nbif1" || w.WAN2Mark != "0x3" {
			t.Fatal(w, err)
		}
	}
	if _, err := r.resolve(stockRules, "ppp0"); err == nil {
		t.Fatal("accepted swapped manual override")
	}
	if _, err := r.resolve(strings.ReplaceAll(stockRules, "nbif1", "test1"), ""); err == nil {
		t.Fatal("accepted interface conflict")
	}
	if _, err := r.resolve(strings.ReplaceAll(stockRules, "0x3", "0x2"), ""); err == nil {
		t.Fatal("accepted duplicate mark")
	}
}
func TestMissingRuntime(t *testing.T) {
	r := parseRuntime("unsupported", "")
	if _, err := r.resolve(stockRules, ""); err != nil {
		t.Fatal(err)
	}
	r = parseRuntime(strings.Replace(stockReport, "[1] [DEV.IP.IF3]", "[0] [DEV.IP.IF3]", 1), stockReport)
	if r.SecondUp || !r.MainUp || r.Second != "DEV.IP.IF3" {
		t.Fatal(r)
	}
	if _, err := r.resolve(strings.Split(stockRules, "10030:")[0], ""); err == nil {
		t.Fatal("missing secondary route")
	}
}
