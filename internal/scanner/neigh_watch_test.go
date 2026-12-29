package scanner

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

// buildNeighMsg builds one netlink RTM_NEWNEIGH/RTM_DELNEIGH message with
// NDA_DST + optional NDA_LLADDR for parser tests.
func buildNeighMsg(typ uint16, family uint8, ifindex int32, state uint16, flags uint8, ip [4]byte, mac []byte) []byte {
	// body = 12-byte ndmsg + attrs
	attrs := []byte{}
	addAttr := func(atype uint16, payload []byte) {
		alen := uint16(4 + len(payload))
		a := make([]byte, 4+len(payload)+2)
		binary.NativeEndian.PutUint16(a[0:2], alen)
		binary.NativeEndian.PutUint16(a[2:4], atype)
		copy(a[4:], payload)
		attrLen := int((alen + 3) &^ 3)
		attrs = append(attrs, a[:attrLen]...)
	}
	addAttr(ndaDst, ip[:])
	if mac != nil {
		addAttr(ndaLlAddr, mac)
	}
	total := nlmsgHdrLen + ndMsgLen + len(attrs)
	msg := make([]byte, total)
	binary.NativeEndian.PutUint32(msg[0:4], uint32(total))
	binary.NativeEndian.PutUint16(msg[4:6], typ)
	binary.NativeEndian.PutUint16(msg[6:8], 0)
	body := msg[nlmsgHdrLen:]
	body[0] = family
	binary.NativeEndian.PutUint32(body[4:8], uint32(ifindex))
	binary.NativeEndian.PutUint16(body[8:10], state)
	body[10] = flags
	copy(body[ndMsgLen:], attrs)
	return msg
}

func TestParseNetlinkNeighborMessage(t *testing.T) {
	mac := []byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	msg := buildNeighMsg(rtmNewNeigh, afInet, 7, nudReachable|nudDelay, ntfRouter, [4]byte{192, 168, 1, 95}, mac)
	ev, ok := ParseNetlinkNeighborMessage(msg)
	if !ok {
		t.Fatal("expected a parsed neighbor event")
	}
	if ev.Kind != NeighborEventNew || ev.IfIndex != 7 || ev.IP != "192.168.1.95" || ev.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Errorf("unexpected event: %+v", ev)
	}
	if ev.State != "REACHABLE" || !ev.IsRouter {
		t.Errorf("state/flags: %+v", ev)
	}
	if !NeighborEventPositive(ev.State) {
		t.Error("REACHABLE must be positive")
	}

	// DELNEIGH without LLADDR: hint event, no MAC.
	del := buildNeighMsg(rtmDelNeigh, afInet, 7, nudNoneOrStale(), 0, [4]byte{192, 168, 1, 96}, nil)
	ev2, ok := ParseNetlinkNeighborMessage(del)
	if !ok {
		t.Fatal("expected parsed del event")
	}
	if ev2.Kind != NeighborEventDel || ev2.IP != "192.168.1.96" || ev2.MAC != "" {
		t.Errorf("unexpected del event: %+v", ev2)
	}
	if !NeighborEventOfflineHint(ev2.Kind, ev2.State) {
		t.Error("DELNEIGH must be an offline hint")
	}
	if NeighborEventPositive(ev2.State) {
		t.Error("STALE must not be positive")
	}
}

func nudNoneOrStale() uint16 { return nudStale }

func TestParseNetlinkNeighborMessagesIgnoresOtherAndMalformed(t *testing.T) {
	mac := []byte{1, 2, 3, 4, 5, 6}
	good := buildNeighMsg(rtmNewNeigh, afInet, 2, nudReachable, 0, [4]byte{10, 0, 0, 5}, mac)
	// A route message (type 24) and garbage must be skipped.
	route := make([]byte, 24)
	binary.NativeEndian.PutUint32(route[0:4], 24)
	binary.NativeEndian.PutUint16(route[4:6], 24)
	buf := append(append([]byte{}, route...), good...)
	buf = append(buf, []byte{0xff, 0x00, 0x01}...) // trailing garbage
	events := ParseNetlinkNeighborMessages(buf)
	if len(events) != 1 || events[0].IP != "10.0.0.5" {
		t.Fatalf("events = %+v, want one neighbor", events)
	}
	if got := ParseNetlinkNeighborMessages(nil); len(got) != 0 {
		t.Errorf("nil buffer: %+v", got)
	}
	// Truncated message length larger than the buffer is ignored.
	trunc := append([]byte{}, good...)
	binary.NativeEndian.PutUint32(trunc[0:4], uint32(len(good)+100))
	if got := ParseNetlinkNeighborMessages(trunc); len(got) != 0 {
		t.Errorf("truncated buffer parsed: %+v", got)
	}
	// Message with no NDA_DST parses as not ok.
	noDst := make([]byte, nlmsgHdrLen+ndMsgLen)
	binary.NativeEndian.PutUint32(noDst[0:4], uint32(len(noDst)))
	binary.NativeEndian.PutUint16(noDst[4:6], rtmNewNeigh)
	if _, ok := ParseNetlinkNeighborMessage(noDst); ok {
		t.Error("message without NDA_DST must be rejected")
	}
}

func TestFilterNeighborEvent(t *testing.T) {
	base := NeighborEvent{Kind: NeighborEventNew, Family: afInet, IfIndex: 7,
		IP: "192.168.1.95", MAC: "AA:BB:CC:DD:EE:FF", State: "REACHABLE"}
	ev, ok := FilterNeighborEvent(base, 7, "192.168.1.0/24")
	if !ok || ev.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("valid event filtered out: %+v ok=%v", ev, ok)
	}
	// Other interface (docker0/tailscale0) dropped.
	e := base
	e.IfIndex = 9
	if _, ok := FilterNeighborEvent(e, 7, "192.168.1.0/24"); ok {
		t.Error("other interface must be dropped")
	}
	// Out-of-subnet IP dropped.
	e = base
	e.IP = "10.1.2.3"
	if _, ok := FilterNeighborEvent(e, 7, "192.168.1.0/24"); ok {
		t.Error("non-LAN IP must be dropped")
	}
	// IPv6 / non-INET dropped.
	e = base
	e.Family = 10
	if _, ok := FilterNeighborEvent(e, 7, "192.168.1.0/24"); ok {
		t.Error("IPv6 family must be dropped")
	}
	// Zero / broadcast / multicast MAC dropped (and positive event without
	// MAC is invalid).
	for _, mac := range []string{"00:00:00:00:00:00", "ff:ff:ff:ff:ff:ff", "01:00:5e:00:00:01"} {
		e = base
		e.MAC = mac
		if _, ok := FilterNeighborEvent(e, 7, "192.168.1.0/24"); ok {
			t.Errorf("MAC %s must be dropped", mac)
		}
	}
	// Positive event with empty MAC dropped, but a DEL hint with empty MAC is
	// kept (DELNEIGH often has no LLADDR).
	e = base
	e.MAC = ""
	if _, ok := FilterNeighborEvent(e, 7, "192.168.1.0/24"); ok {
		t.Error("positive event without MAC must be dropped")
	}
	e.Kind = NeighborEventDel
	e.State = "STALE"
	if ev, ok := FilterNeighborEvent(e, 7, "192.168.1.0/24"); !ok || ev.IP != "192.168.1.95" {
		t.Errorf("DEL hint without MAC should be kept: %+v ok=%v", ev, ok)
	}
	// Link-local / multicast IPs dropped by IsIgnoredIPv4.
	for _, ip := range []string{"169.254.1.1", "224.0.0.1", "255.255.255.255"} {
		e = base
		e.IP = ip
		if _, ok := FilterNeighborEvent(e, 7, "192.168.1.0/24"); ok {
			t.Errorf("IP %s must be dropped", ip)
		}
	}
	_ = netip.MustParseAddr("192.168.1.1")
}

func TestNeighborEventStateHelpers(t *testing.T) {
	for _, s := range []string{"REACHABLE", "PERMANENT", "NOARP"} {
		if !NeighborEventPositive(s) {
			t.Errorf("%s should be positive", s)
		}
	}
	for _, s := range []string{"STALE", "DELAY", "PROBE", "FAILED", "INCOMPLETE", "UNKNOWN"} {
		if NeighborEventPositive(s) {
			t.Errorf("%s must not be positive", s)
		}
	}
	for _, s := range []string{"FAILED", "INCOMPLETE"} {
		if !NeighborEventOfflineHint(NeighborEventNew, s) {
			t.Errorf("%s should be an offline hint", s)
		}
	}
	if NeighborEventOfflineHint(NeighborEventNew, "STALE") {
		t.Error("STALE is not an offline hint")
	}
	if !NeighborEventOfflineHint(NeighborEventDel, "REACHABLE") {
		t.Error("DELNEIGH is an offline hint")
	}
}
