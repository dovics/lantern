package scanner

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

// DNSRecordKind identifies the parsed record types LANtern cares about.
const (
	RecordPTR   = "PTR"
	RecordSRV   = "SRV"
	RecordTXT   = "TXT"
	RecordA     = "A"
	RecordOther = "other"
)

// MDNSRecord is a single decoded mDNS resource record (from any section).
type MDNSRecord struct {
	Section string   `json:"section"` // answer|authority|additional
	Name    string   `json:"name"`    // owner name, lower-case, trailing dot stripped
	Type    string   `json:"type"`    // PTR|SRV|TXT|A|other
	PTR     string   `json:"ptr,omitempty"`
	SRV     *SRVData `json:"srv,omitempty"`
	TXT     []string `json:"txt,omitempty"`
	A       string   `json:"a,omitempty"`
	TTL     uint32   `json:"ttl"`
}

// SRVData is the payload of an SRV record.
type SRVData struct {
	Priority uint16 `json:"priority"`
	Weight   uint16 `json:"weight"`
	Port     uint16 `json:"port"`
	Target   string `json:"target"` // host name, lower-case, trailing dot stripped
}

// MDNSQuestion is a question from a parsed mDNS message.
type MDNSQuestion struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// MDNSMessage is a parsed mDNS packet.
type MDNSMessage struct {
	ID          uint16
	Response    bool
	Truncated   bool
	OpCode      uint16
	Questions   []MDNSQuestion
	Records     []MDNSRecord
	Additionals []MDNSRecord // non-A/AAAA additional records (SVCB, etc.) are skipped
}

func cleanDNSName(n dnsmessage.Name) string {
	s := strings.ToLower(strings.TrimSuffix(n.String(), "."))
	return s
}

func recordTypeName(t dnsmessage.Type) string {
	switch t {
	case dnsmessage.TypePTR:
		return RecordPTR
	case dnsmessage.TypeSRV:
		return RecordSRV
	case dnsmessage.TypeTXT:
		return RecordTXT
	case dnsmessage.TypeA:
		return RecordA
	default:
		return RecordOther
	}
}

// ParseMDNS decodes an mDNS wire message. Unknown record types are skipped
// (not an error). A malformed packet returns a best-effort partial result plus
// an error when nothing at all could be parsed.
func ParseMDNS(raw []byte) (*MDNSMessage, error) {
	if len(raw) < 12 {
		return nil, errors.New("mdns: packet too short")
	}
	var p dnsmessage.Parser
	hdr, err := p.Start(raw)
	if err != nil {
		return nil, fmt.Errorf("mdns: header: %w", err)
	}
	msg := &MDNSMessage{
		ID:        hdr.ID,
		Response:  hdr.Response,
		Truncated: hdr.Truncated,
		OpCode:    uint16(hdr.OpCode),
	}
	questions, err := p.AllQuestions()
	if err != nil {
		// Keep partial results.
		return msg, nil
	}
	for _, q := range questions {
		msg.Questions = append(msg.Questions, MDNSQuestion{
			Name: cleanDNSName(q.Name),
			Type: recordTypeName(q.Type),
		})
	}
	parseSection := func(section string, records []dnsmessage.Resource, dst *[]MDNSRecord) {
		for _, r := range records {
			rec := MDNSRecord{
				Section: section,
				Name:    cleanDNSName(r.Header.Name),
				Type:    recordTypeName(r.Header.Type),
				TTL:     r.Header.TTL,
			}
			switch body := r.Body.(type) {
			case *dnsmessage.PTRResource:
				rec.PTR = cleanDNSName(body.PTR)
			case *dnsmessage.SRVResource:
				rec.SRV = &SRVData{
					Priority: body.Priority,
					Weight:   body.Weight,
					Port:     body.Port,
					Target:   cleanDNSName(body.Target),
				}
			case *dnsmessage.TXTResource:
				rec.TXT = append([]string(nil), body.TXT...)
			case *dnsmessage.AResource:
				rec.A = netip.AddrFrom4(body.A).String()
			default:
				rec.Type = RecordOther
			}
			if rec.Type == RecordOther {
				continue
			}
			*dst = append(*dst, rec)
		}
	}
	answers, err := p.AllAnswers()
	if err != nil && len(answers) == 0 {
		return msg, nil
	}
	parseSection("answer", answers, &msg.Records)
	auth, err := p.AllAuthorities()
	if err == nil {
		parseSection("authority", auth, &msg.Records)
	}
	add, err := p.AllAdditionals()
	if err == nil {
		parseSection("additional", add, &msg.Additionals)
		// Also fold non-A additionals (SRV/TXT) into Records for convenience.
		for _, r := range msg.Additionals {
			if r.Type != RecordA {
				msg.Records = append(msg.Records, r)
			}
		}
	}
	return msg, nil
}

// BuildMDNSQuery constructs a standard mDNS query (unicast response bit
// QU=false, i.e. multicast response) with the given questions.
func BuildMDNSQuery(id uint16, names []string, qtype dnsmessage.Type, unicast bool) ([]byte, error) {
	msg := dnsmessage.Message{
		Header: dnsmessage.Header{ID: id, Response: false, OpCode: 0, RecursionDesired: false},
	}
	for _, name := range names {
		n, err := dnsmessage.NewName(fqdn(name))
		if err != nil {
			return nil, fmt.Errorf("mdns: bad question name %q: %w", name, err)
		}
		msg.Questions = append(msg.Questions, dnsmessage.Question{
			Name:  n,
			Type:  qtype,
			Class: dnsmessage.ClassINET,
		})
	}
	raw, err := msg.Pack()
	if err != nil {
		return nil, fmt.Errorf("mdns: pack query: %w", err)
	}
	if unicast && len(raw) >= 4 {
		// The QU bit is the top bit of the class field of the first question;
		// dnsmessage does not expose it, so flip it in the wire bytes.
		// It is only valid without name compression (a single question with
		// no answers packs uncompressed).
		raw = setFirstQuestionUnicastBit(raw)
	}
	return raw, nil
}

// BuildMDNSQueryQU constructs a query with the QU (unicast-response) bit set
// on every question, so responders reply directly to the querying socket's
// address instead of the multicast group.
func BuildMDNSQueryQU(names []string, qtype dnsmessage.Type) ([]byte, error) {
	raw, err := BuildMDNSQuery(0, names, qtype, false)
	if err != nil || len(raw) == 0 {
		return raw, err
	}
	return setAllQuestionUnicastBits(raw), nil
}

// setAllQuestionUnicastBits ORs 0x8000 into the QCLASS of every question.
func setAllQuestionUnicastBits(raw []byte) []byte {
	if len(raw) < 12 {
		return raw
	}
	qd := int(binary.BigEndian.Uint16(raw[4:6]))
	off := 12
	for q := 0; q < qd && off < len(raw); q++ {
		for off < len(raw) {
			l := int(raw[off])
			if l == 0 {
				off++
				break
			}
			if l&0xc0 == 0xc0 {
				off += 2
				break
			}
			off += 1 + l
		}
		// off points at QTYPE; QCLASS is the next 2 bytes.
		if off+4 > len(raw) {
			break
		}
		cls := binary.BigEndian.Uint16(raw[off+2 : off+4])
		binary.BigEndian.PutUint16(raw[off+2:off+4], cls|0x8000)
		off += 4 // QTYPE + QCLASS
	}
	return raw
}

func fqdn(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || name == "." {
		return "."
	}
	if !strings.HasSuffix(name, ".") {
		return name + "."
	}
	return name
}

// setFirstQuestionUnicastBit sets the top bit of the QCLASS field of the
// first question. It parses the question name length to find the class offset.
func setFirstQuestionUnicastBit(raw []byte) []byte {
	off := 12
	for off < len(raw) {
		l := int(raw[off])
		if l == 0 {
			off++
			break
		}
		if l&0xc0 == 0xc0 {
			off += 2
			break
		}
		off += 1 + l
	}
	// off points at QTYPE; QCLASS follows it.
	if off+4 > len(raw) {
		return raw
	}
	cls := binary.BigEndian.Uint16(raw[off+2 : off+4])
	binary.BigEndian.PutUint16(raw[off+2:off+4], cls|0x8000)
	return raw
}

// ServiceTypeFromInstance extracts the service type from a DNS-SD instance
// name. "Living Room._airplay._tcp.local" -> "_airplay._tcp.local"; names
// without a service label (e.g. bare hostnames) return "".
func ServiceTypeFromInstance(instance string) string {
	s := strings.ToLower(strings.TrimSuffix(instance, "."))
	// Service types start with "_<service>._tcp" / "._udp".
	parts := strings.Split(s, ".")
	for i := 0; i < len(parts)-1; i++ {
		if strings.HasPrefix(parts[i], "_") && (parts[i+1] == "_tcp" || parts[i+1] == "_udp") {
			return strings.Join(parts[i:], ".")
		}
	}
	return ""
}

// ServiceLabel converts a DNS-SD service type into a short label used in the
// device "services" list: "_airplay._tcp.local." -> "airplay",
// "_companion-link._tcp.local." -> "companion-link", "_services._dns-sd._udp.local."
// -> "_services".
func ServiceLabel(serviceType string) string {
	s := strings.ToLower(strings.Trim(strings.TrimSuffix(serviceType, "."), "."))
	parts := strings.Split(s, ".")
	if len(parts) == 0 {
		return ""
	}
	first := strings.TrimPrefix(parts[0], "_")
	if first == "services" {
		return "" // meta-query collection type, not a real service
	}
	// Underscore to dash keeps labels readable and consistent ("_googlecast").
	return strings.ReplaceAll(first, "_", "-")
}

// TXTMap parses DNS-SD TXT records ("key=value" or bare "key") into a map.
func TXTMap(txt []string) map[string]string {
	out := map[string]string{}
	for _, item := range txt {
		k, v, ok := strings.Cut(item, "=")
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		if !ok {
			v = ""
		}
		out[k] = v
	}
	return out
}

// ReverseNameForIP returns the mDNS reverse PTR name for an IPv4 address:
// "192.168.1.110" -> "110.1.168.192.in-addr.arpa".
func ReverseNameForIP(ip string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil || !addr.Is4() {
		return ""
	}
	a := addr.As4()
	return fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa", a[3], a[2], a[1], a[0])
}

// ipFromReverseName parses "110.1.168.192.in-addr.arpa" back to "192.168.1.110".
func ipFromReverseName(name string) string {
	n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if !strings.HasSuffix(n, ".in-addr.arpa") {
		return ""
	}
	parts := strings.Split(strings.TrimSuffix(n, ".in-addr.arpa"), ".")
	if len(parts) != 4 {
		return ""
	}
	for i := 0; i < 2; i++ {
		parts[i], parts[3-i] = parts[3-i], parts[i]
	}
	ip := strings.Join(parts, ".")
	if _, err := netip.ParseAddr(ip); err != nil {
		return ""
	}
	return ip
}

// txtModelVendor extracts a device model and manufacturer hint from mDNS TXT
// records. Common keys: model/md (Apple device-info), am (Apple model),
// modelName, manufacturer, vendor; sy/mfg suffix matches.
func txtModelVendor(owner string, txt []string) (model, vendor string) {
	if len(txt) == 0 {
		return "", ""
	}
	m := map[string]string{}
	for k, v := range TXTMap(txt) {
		if v != "" {
			m[k] = v
		}
	}
	ownerLower := strings.ToLower(owner)
	for _, key := range []string{"model", "md", "modelname", "model_name", "product", "am"} {
		if v, ok := m[key]; ok && v != "" {
			// "am" on Apple device-info is Apple's internal model code; skip
			// unless no other model key exists.
			if key == "am" && model != "" {
				continue
			}
			model = v
		}
	}
	if strings.Contains(ownerLower, "_device-info") && model == "" {
		if v := m["model"]; v != "" {
			model = v
		}
	}
	for _, key := range []string{"manufacturer", "vendor", "mfg", "mn", "sy"} {
		if v, ok := m[key]; ok && v != "" {
			vendor = v
			break
		}
	}
	// Apple device-info records do not carry a vendor TXT; infer it from the
	// service type.
	if vendor == "" && (strings.Contains(ownerLower, "_device-info") || strings.Contains(ownerLower, "_companion-link") || strings.Contains(ownerLower, "_airplay") || strings.Contains(ownerLower, "_raop")) && model != "" {
		if strings.HasPrefix(strings.ToLower(model), "ipad") || strings.HasPrefix(strings.ToLower(model), "iphone") || strings.HasPrefix(strings.ToLower(model), "mac") || strings.HasPrefix(strings.ToLower(model), "apple") || strings.HasPrefix(strings.ToLower(model), "j") || strings.HasPrefix(strings.ToLower(model), "d") {
			// Apple model codes are like J407AP, iPad16,1, MacBookPro...
			vendor = "Apple"
		}
	}
	return strings.TrimSpace(model), strings.TrimSpace(vendor)
}
