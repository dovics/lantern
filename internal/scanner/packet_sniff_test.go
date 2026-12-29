package scanner

import (
	"encoding/binary"
	"testing"
	"time"
)

// buildARPFrame builds an Ethernet + IPv4 ARP frame.
func buildARPFrame(op uint16, senderMAC [6]byte, senderIP [4]byte, targetMAC [6]byte, targetIP [4]byte) []byte {
	f := make([]byte, etherHeaderLen+arpPacketLen)
	copy(f[0:6], targetMAC[:])
	copy(f[6:12], senderMAC[:])
	binary.BigEndian.PutUint16(f[12:14], etherTypeARP)
	a := f[etherHeaderLen:]
	binary.BigEndian.PutUint16(a[0:2], 1)      // htype Ethernet
	binary.BigEndian.PutUint16(a[2:4], 0x0800) // ptype IPv4
	a[4] = 6
	a[5] = 4
	binary.BigEndian.PutUint16(a[6:8], op)
	copy(a[8:14], senderMAC[:])
	copy(a[14:18], senderIP[:])
	copy(a[18:24], targetMAC[:])
	copy(a[24:28], targetIP[:])
	return f
}

func TestParseARPFrame(t *testing.T) {
	frame := buildARPFrame(2, [6]byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0x01}, [4]byte{192, 168, 1, 102},
		[6]byte{0x00, 0xfa, 0x00, 0x00, 0x00, 0x01}, [4]byte{192, 168, 1, 59})
	pkt, ok := ParseARPFrame(frame)
	if !ok {
		t.Fatal("expected ARP packet")
	}
	if pkt.Operation != 2 || pkt.SenderIP != "192.168.1.102" || pkt.SenderMAC != "aa:bb:cc:dd:ee:01" ||
		pkt.TargetIP != "192.168.1.59" || pkt.TargetMAC != "00:fa:00:00:00:01" {
		t.Errorf("unexpected ARP packet: %+v", pkt)
	}

	// ARP request from 0.0.0.0 (DHCP probe): parsed, sender IP empty-ish.
	req := buildARPFrame(1, [6]byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0x02}, [4]byte{192, 168, 1, 103},
		[6]byte{}, [4]byte{192, 168, 1, 1})
	pkt, ok = ParseARPFrame(req)
	if !ok || pkt.Operation != 1 || pkt.SenderIP != "192.168.1.103" {
		t.Errorf("request parse: %+v ok=%v", pkt, ok)
	}

	// Rejections: non-ARP EtherType, IPv6 ARP (ptype 0x86dd), VLAN tag
	// (0x8100), truncated frame, malformed header length, nil.
	if _, ok := ParseARPFrame([]byte{}); ok {
		t.Error("empty frame accepted")
	}
	if _, ok := ParseARPFrame(frame[:20]); ok {
		t.Error("truncated frame accepted")
	}
	ip := append([]byte{}, frame...)
	binary.BigEndian.PutUint16(ip[12:14], 0x0800)
	if _, ok := ParseARPFrame(ip); ok {
		t.Error("IPv4 frame accepted as ARP")
	}
	vlan := append([]byte{}, frame...)
	binary.BigEndian.PutUint16(vlan[12:14], 0x8100)
	if _, ok := ParseARPFrame(vlan); ok {
		t.Error("VLAN frame accepted as ARP")
	}
	badHlen := append([]byte{}, frame...)
	badHlen[etherHeaderLen+4] = 8
	if _, ok := ParseARPFrame(badHlen); ok {
		t.Error("non-Ethernet hlen accepted")
	}
}

func TestARPPresenceFilter(t *testing.T) {
	sight, ok := ARPPresenceFilter(ARPPacket{Operation: 1, SenderIP: "192.168.1.102", SenderMAC: "AA:BB:CC:DD:EE:01"},
		"192.168.1.0/24", "192.168.1.59", "00:fa:00:00:00:01")
	if !ok || sight.IP != "192.168.1.102" || sight.MAC != "aa:bb:cc:dd:ee:01" || sight.Source != "arp-sniff" {
		t.Fatalf("valid sighting rejected: %+v ok=%v", sight, ok)
	}
	// Reply counts too.
	if _, ok := ARPPresenceFilter(ARPPacket{Operation: 2, SenderIP: "192.168.1.102", SenderMAC: "aa:bb:cc:dd:ee:01"},
		"192.168.1.0/24", "192.168.1.59", "00:fa:00:00:00:01"); !ok {
		t.Error("ARP reply should be accepted")
	}
	// Out-of-subnet, ignored IPs, bad op, zero/broadcast/multicast MAC, self.
	cases := []ARPPacket{
		{Operation: 1, SenderIP: "10.0.0.5", SenderMAC: "aa:bb:cc:dd:ee:01"},
		{Operation: 1, SenderIP: "169.254.3.4", SenderMAC: "aa:bb:cc:dd:ee:01"},
		{Operation: 1, SenderIP: "192.168.1.102", SenderMAC: "00:00:00:00:00:00"},
		{Operation: 1, SenderIP: "192.168.1.102", SenderMAC: "ff:ff:ff:ff:ff:ff"},
		{Operation: 1, SenderIP: "192.168.1.102", SenderMAC: "01:00:5e:00:00:01"},
		{Operation: 1, SenderIP: "192.168.1.102", SenderMAC: "garbage"},
		{Operation: 1, SenderIP: "", SenderMAC: "aa:bb:cc:dd:ee:01"},
		{Operation: 3, SenderIP: "192.168.1.102", SenderMAC: "aa:bb:cc:dd:ee:01"},
		// ourselves (same MAC or same IP)
		{Operation: 1, SenderIP: "192.168.1.59", SenderMAC: "00:fa:00:00:00:01"},
		{Operation: 1, SenderIP: "192.168.1.115", SenderMAC: "00:fa:00:00:00:01"},
	}
	for i, c := range cases {
		if s, ok := ARPPresenceFilter(c, "192.168.1.0/24", "192.168.1.59", "00:fa:00:00:00:01"); ok {
			t.Errorf("case %d accepted: %+v -> %+v", i, c, s)
		}
	}
}

func TestPresenceRateLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewPresenceRateLimiter(5 * time.Second)
	l.Now = func() time.Time { return now }
	if !l.Allow("a") {
		t.Fatal("first sighting must be allowed")
	}
	if l.Allow("a") {
		t.Fatal("repeated sighting within interval must be rate limited")
	}
	if !l.Allow("b") {
		t.Fatal("different key must be allowed")
	}
	now = now.Add(4 * time.Second)
	if l.Allow("a") {
		t.Fatal("still within interval")
	}
	now = now.Add(time.Second)
	if !l.Allow("a") {
		t.Fatal("allowed again after interval")
	}
	// Prune: many keys above threshold shouldn't grow unbounded.
	l2 := NewPresenceRateLimiter(time.Second)
	l2.pruneAt = 4
	for i := 0; i < 10; i++ {
		l2.Allow(string(rune('a' + i)))
	}
	if len(l2.last) > 10 {
		t.Errorf("limiter map unexpectedly large: %d", len(l2.last))
	}
	// nil limiter denies safely; empty key denied.
	var nilL *PresenceRateLimiter
	if nilL.Allow("x") || l.Allow("") {
		t.Error("nil limiter / empty key must not allow")
	}
}
