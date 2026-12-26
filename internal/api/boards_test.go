package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/dovics/lantern/internal/notify"
)

func boardReq(t *testing.T, h http.Handler, method, path, body string) (int, map[string]any) {
	t.Helper()
	rec := doJSON(t, h, method, path, body)
	var m map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
	}
	return rec.Code, m
}

func TestBoardsListEmptyAndCreate(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()

	// Empty list.
	code, body := boardReq(t, h, "GET", "/api/topology/boards", "")
	if code != 200 {
		t.Fatalf("list = %d %v", code, body)
	}
	if body["count"].(float64) != 0 {
		t.Errorf("count = %v", body["count"])
	}
	if boards, ok := body["boards"].([]any); !ok || len(boards) != 0 {
		t.Errorf("boards = %#v, want []", body["boards"])
	}

	// Create with positions; floats and unknown device ids must round-trip.
	payload := `{"name":"  常用设备  ","positions":{"7":{"x":-120.25,"y":40},"1":{"x":0,"y":0},"99999":{"x":20000,"y":-20000}}}`
	code, created := boardReq(t, h, "POST", "/api/topology/boards", payload)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, created)
	}
	if created["id"].(float64) != 1 || created["name"] != "常用设备" {
		t.Errorf("created = %v", created)
	}
	if created["device_count"].(float64) != 3 {
		t.Errorf("device_count = %v", created["device_count"])
	}
	pos := created["positions"].(map[string]any)
	p7 := pos["7"].(map[string]any)
	if p7["x"].(float64) != -120.25 || p7["y"].(float64) != 40 {
		t.Errorf("position 7 = %v", p7)
	}
	if _, ok := pos["99999"]; !ok {
		t.Errorf("unknown device id was not preserved: %v", pos)
	}
	if created["created_at"].(float64) == 0 || created["updated_at"].(float64) == 0 {
		t.Errorf("timestamps missing: %v", created)
	}

	// Create without positions defaults to {}.
	code, created2 := boardReq(t, h, "POST", "/api/topology/boards", `{"name":"空面板"}`)
	if code != http.StatusCreated {
		t.Fatalf("create without positions = %d %v", code, created2)
	}
	if created2["positions"] == nil || len(created2["positions"].(map[string]any)) != 0 || created2["device_count"].(float64) != 0 {
		t.Errorf("default positions = %v", created2["positions"])
	}

	// GET list returns both, ordered by created_at/id, with count.
	code, list := boardReq(t, h, "GET", "/api/topology/boards", "")
	if code != 200 || list["count"].(float64) != 2 {
		t.Fatalf("list = %d %v", code, list)
	}
	boards := list["boards"].([]any)
	if boards[0].(map[string]any)["name"] != "常用设备" || boards[1].(map[string]any)["name"] != "空面板" {
		t.Errorf("list order = %v", boards)
	}

	// GET single, 404, invalid id.
	code, one := boardReq(t, h, "GET", "/api/topology/boards/1", "")
	if code != 200 || one["name"] != "常用设备" {
		t.Errorf("get = %d %v", code, one)
	}
	code, _ = boardReq(t, h, "GET", "/api/topology/boards/999", "")
	if code != http.StatusNotFound {
		t.Errorf("get missing = %d, want 404", code)
	}
	code, _ = boardReq(t, h, "GET", "/api/topology/boards/abc", "")
	if code != http.StatusBadRequest {
		t.Errorf("get invalid id = %d, want 400", code)
	}
}

func TestBoardsCreateValidation(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()

	// 40 runes is accepted; 41 is rejected (rune count, not byte count).
	forty := strings.Repeat("面", 40)
	code, body := boardReq(t, h, "POST", "/api/topology/boards", fmt.Sprintf(`{"name":%q}`, forty))
	if code != http.StatusCreated {
		t.Fatalf("40-rune name = %d %v", code, body)
	}
	// Clean up so the limit test below is unaffected.
	boardReq(t, h, "DELETE", "/api/topology/boards/1", "")

	manyPositions := func(n int) string {
		parts := make([]string, 0, n)
		for i := 1; i <= n; i++ {
			parts = append(parts, fmt.Sprintf(`"%d":{"x":%d,"y":%d}`, i, i, -i))
		}
		return "{" + strings.Join(parts, ",") + "}"
	}

	bad := []struct {
		name string
		body string
	}{
		{"missing name", `{}`},
		{"empty name", `{"name":""}`},
		{"blank name", `{"name":"   "}`},
		{"null name", `{"name":null}`},
		{"numeric name", `{"name":123}`},
		{"41-rune name", fmt.Sprintf(`{"name":%q}`, strings.Repeat("面", 41))},
		{"positions array", `{"name":"a","positions":[]}`},
		{"positions string", `{"name":"a","positions":"{}"}`},
		{"key not numeric", `{"name":"a","positions":{"abc":{"x":0,"y":0}}}`},
		{"key zero", `{"name":"a","positions":{"0":{"x":0,"y":0}}}`},
		{"key negative", `{"name":"a","positions":{"-1":{"x":0,"y":0}}}`},
		{"key leading zero", `{"name":"a","positions":{"07":{"x":0,"y":0}}}`},
		{"key decimal", `{"name":"a","positions":{"1.5":{"x":0,"y":0}}}`},
		{"key overflow", `{"name":"a","positions":{"99999999999999999999":{"x":0,"y":0}}}`},
		{"point not object", `{"name":"a","positions":{"1":[0,0]}}`},
		{"point null", `{"name":"a","positions":{"1":null}}`},
		{"point missing x", `{"name":"a","positions":{"1":{"y":0}}}`},
		{"point missing y", `{"name":"a","positions":{"1":{"x":0}}}`},
		{"point string x", `{"name":"a","positions":{"1":{"x":"10","y":0}}}`},
		{"point null x", `{"name":"a","positions":{"1":{"x":null,"y":0}}}`},
		{"point bool y", `{"name":"a","positions":{"1":{"x":0,"y":true}}}`},
		{"point extra field", `{"name":"a","positions":{"1":{"x":0,"y":0,"z":1}}}`},
		{"point x too large", `{"name":"a","positions":{"1":{"x":20000.5,"y":0}}}`},
		{"point y too negative", `{"name":"a","positions":{"1":{"x":0,"y":-20001}}}`},
		{"point overflow", `{"name":"a","positions":{"1":{"x":1e999,"y":0}}}`},
		{"too many positions", fmt.Sprintf(`{"name":"a","positions":%s}`, manyPositions(501))},
		{"invalid json", `{"name":`},
		{"null body", `null`},
		{"array body", `[]`},
	}
	for _, tc := range bad {
		code, body := boardReq(t, h, "POST", "/api/topology/boards", tc.body)
		if code != http.StatusBadRequest {
			t.Errorf("%s: status = %d body=%v, want 400", tc.name, code, body)
			continue
		}
		msg, _ := body["error"].(string)
		if msg == "" {
			t.Errorf("%s: missing error message: %v", tc.name, body)
		}
	}

	// 500 positions is allowed; boundary coordinates ±20000 are allowed.
	code, body = boardReq(t, h, "POST", "/api/topology/boards", fmt.Sprintf(`{"name":"满","positions":%s}`, manyPositions(500)))
	if code != http.StatusCreated {
		t.Fatalf("500 positions = %d %v", code, body)
	}
	if body["device_count"].(float64) != 500 {
		t.Errorf("device_count = %v", body["device_count"])
	}
	code, body = boardReq(t, h, "POST", "/api/topology/boards",
		`{"name":"边界","positions":{"1":{"x":-20000,"y":20000},"2":{"x":0.5,"y":-0.5}}}`)
	if code != http.StatusCreated {
		t.Fatalf("boundary coords = %d %v", code, body)
	}
	// Failed creates did not persist anything beyond the two valid boards.
	code, list := boardReq(t, h, "GET", "/api/topology/boards", "")
	if code != 200 || list["count"].(float64) != 2 {
		t.Errorf("list after validation = %d %v", code, list)
	}
}

func TestBoardsTwentyLimit(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()
	for i := 0; i < 20; i++ {
		code, body := boardReq(t, h, "POST", "/api/topology/boards", fmt.Sprintf(`{"name":"面板 %d"}`, i))
		if code != http.StatusCreated {
			t.Fatalf("create #%d = %d %v", i, code, body)
		}
	}
	code, body := boardReq(t, h, "POST", "/api/topology/boards", `{"name":"第 21 个"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("21st create = %d %v, want 400", code, body)
	}
	if body["error"] == nil || body["max"].(float64) != 20 {
		t.Errorf("limit error body = %v", body)
	}
	code, list := boardReq(t, h, "GET", "/api/topology/boards", "")
	if code != 200 || list["count"].(float64) != 20 {
		t.Errorf("list count = %v", list["count"])
	}
	// Deleting one allows creating again.
	if code, _ := boardReq(t, h, "DELETE", "/api/topology/boards/1", ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d", code)
	}
	if code, body := boardReq(t, h, "POST", "/api/topology/boards", `{"name":"补位"}`); code != http.StatusCreated {
		t.Errorf("create after delete = %d %v", code, body)
	}
}

func TestBoardsUpdatePartialAndDelete(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()

	code, created := boardReq(t, h, "POST", "/api/topology/boards",
		`{"name":"原始","positions":{"7":{"x":-120,"y":40},"1":{"x":0,"y":0}}}`)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, created)
	}
	createdAt := created["created_at"].(float64)

	// PUT name only keeps positions.
	code, body := boardReq(t, h, "PUT", "/api/topology/boards/1", `{"name":"改名"}`)
	if code != 200 {
		t.Fatalf("rename = %d %v", code, body)
	}
	if body["name"] != "改名" || body["device_count"].(float64) != 2 {
		t.Errorf("rename body = %v", body)
	}
	if body["positions"].(map[string]any)["7"].(map[string]any)["x"].(float64) != -120 {
		t.Errorf("positions lost on rename: %v", body["positions"])
	}
	if body["created_at"].(float64) != createdAt {
		t.Errorf("created_at changed: %v -> %v", createdAt, body["created_at"])
	}

	// PUT positions only keeps name and replaces the whole map.
	code, body = boardReq(t, h, "PUT", "/api/topology/boards/1",
		`{"positions":{"7":{"x":-121.5,"y":41.5},"99999":{"x":5,"y":5}}}`)
	if code != 200 {
		t.Fatalf("replace positions = %d %v", code, body)
	}
	if body["name"] != "改名" || body["device_count"].(float64) != 2 {
		t.Errorf("replace body = %v", body)
	}
	pos := body["positions"].(map[string]any)
	if _, stale := pos["1"]; stale {
		t.Errorf("old position 1 survived: %v", pos)
	}
	if pos["7"].(map[string]any)["x"].(float64) != -121.5 || pos["7"].(map[string]any)["y"].(float64) != 41.5 {
		t.Errorf("position 7 = %v", pos["7"])
	}

	// PUT with {} body is a no-op returning the full board.
	code, body = boardReq(t, h, "PUT", "/api/topology/boards/1", `{}`)
	if code != 200 || body["name"] != "改名" || body["device_count"].(float64) != 2 {
		t.Errorf("noop put = %d %v", code, body)
	}
	// null fields are treated as omitted on PUT.
	code, body = boardReq(t, h, "PUT", "/api/topology/boards/1", `{"name":null,"positions":null}`)
	if code != 200 || body["name"] != "改名" || body["device_count"].(float64) != 2 {
		t.Errorf("null-field put = %d %v", code, body)
	}

	// PUT positions:{} clears positions but keeps name.
	code, body = boardReq(t, h, "PUT", "/api/topology/boards/1", `{"positions":{}}`)
	if code != 200 || body["name"] != "改名" || body["device_count"].(float64) != 0 {
		t.Errorf("clear positions = %d %v", code, body)
	}
	if len(body["positions"].(map[string]any)) != 0 {
		t.Errorf("positions after clear = %v", body["positions"])
	}

	// PUT validation errors.
	for _, tc := range []struct{ name, body string }{
		{"blank name", `{"name":"   "}`},
		{"long name", fmt.Sprintf(`{"name":%q}`, strings.Repeat("x", 41))},
		{"bad positions", `{"positions":{"x":{"x":0,"y":0}}}`},
		{"bad coord", `{"positions":{"1":{"x":99999,"y":0}}}`},
		{"invalid json", `{`},
	} {
		code, body := boardReq(t, h, "PUT", "/api/topology/boards/1", tc.body)
		if code != http.StatusBadRequest || body["error"] == nil {
			t.Errorf("put %s = %d %v, want 400", tc.name, code, body)
		}
	}
	// 404 and invalid id on PUT.
	if code, _ := boardReq(t, h, "PUT", "/api/topology/boards/999", `{"name":"x"}`); code != http.StatusNotFound {
		t.Errorf("put missing = %d, want 404", code)
	}
	if code, _ := boardReq(t, h, "PUT", "/api/topology/boards/abc", `{"name":"x"}`); code != http.StatusBadRequest {
		t.Errorf("put invalid id = %d, want 400", code)
	}

	// PUT limit on positions (501 entries).
	parts := make([]string, 0, 501)
	for i := 1; i <= 501; i++ {
		parts = append(parts, fmt.Sprintf(`"%d":{"x":0,"y":0}`, i))
	}
	if code, _ := boardReq(t, h, "PUT", "/api/topology/boards/1", `{"positions":{`+strings.Join(parts, ",")+`}}`); code != http.StatusBadRequest {
		t.Errorf("put 501 positions = %d, want 400", code)
	}

	// DELETE: 204, then 404, then list is empty.
	if code, _ := boardReq(t, h, "DELETE", "/api/topology/boards/1", ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", code)
	}
	if code, _ := boardReq(t, h, "DELETE", "/api/topology/boards/1", ""); code != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", code)
	}
	if code, _ := boardReq(t, h, "DELETE", "/api/topology/boards/abc", ""); code != http.StatusBadRequest {
		t.Errorf("delete invalid id = %d, want 400", code)
	}
	code, list := boardReq(t, h, "GET", "/api/topology/boards", "")
	if code != 200 || list["count"].(float64) != 0 || len(list["boards"].([]any)) != 0 {
		t.Errorf("list after delete = %d %v", code, list)
	}
}

func TestBoardsLayoutSSEEvents(t *testing.T) {
	srv, st := newTestServer(t)
	center := notify.NewCenter(st)
	srv.center = center
	events, cancel := center.Subscribe()
	defer cancel()
	h := srv.Handler()

	expect := func(action string, boardID int64) {
		t.Helper()
		select {
		case ev := <-events:
			if ev.Type != notify.EventLayout {
				t.Fatalf("event type = %q, want layout", ev.Type)
			}
			p, _ := ev.Payload.(map[string]any)
			if p["action"] != action || p["board_id"].(int64) != boardID {
				t.Errorf("layout payload = %v, want action=%s board_id=%d", p, action, boardID)
			}
		default:
			t.Errorf("missing layout SSE event action=%s", action)
		}
	}

	if code, body := boardReq(t, h, "POST", "/api/topology/boards", `{"name":"同步"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, body)
	}
	expect("created", 1)
	if code, body := boardReq(t, h, "PUT", "/api/topology/boards/1", `{"name":"同步2"}`); code != 200 {
		t.Fatalf("put = %d %v", code, body)
	}
	expect("updated", 1)
	if code, _ := boardReq(t, h, "DELETE", "/api/topology/boards/1", ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d", code)
	}
	expect("deleted", 1)

	// Failed requests must not emit events.
	boardReq(t, h, "POST", "/api/topology/boards", `{"name":""}`)
	boardReq(t, h, "PUT", "/api/topology/boards/1", `{"name":"x"}`)
	boardReq(t, h, "DELETE", "/api/topology/boards/1", "")
	select {
	case ev := <-events:
		t.Errorf("unexpected layout event on failure: %+v", ev)
	default:
	}
}

func TestBoardsHiddenCreateUpdateList(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()

	// Default hidden on create is an empty array (not null/absent).
	code, plain := boardReq(t, h, "POST", "/api/topology/boards", `{"name":"空面板"}`)
	if code != http.StatusCreated {
		t.Fatalf("create plain = %d %v", code, plain)
	}
	if hid, ok := plain["hidden"].([]any); !ok || len(hid) != 0 {
		t.Errorf("default hidden = %#v, want []", plain["hidden"])
	}
	if plain["hidden_count"].(float64) != 0 {
		t.Errorf("default hidden_count = %v", plain["hidden_count"])
	}

	// POST with hidden: duplicates deduped, unknown-but-valid ids preserved.
	code, created := boardReq(t, h, "POST", "/api/topology/boards",
		`{"name":"隐藏面板","positions":{"7":{"x":-120.25,"y":40},"1":{"x":0,"y":0}},"hidden":["7","99999","7","1","88888","99999"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create with hidden = %d %v", code, created)
	}
	if created["hidden_count"].(float64) != 4 {
		t.Errorf("hidden_count = %v", created["hidden_count"])
	}
	hid := created["hidden"].([]any)
	want := []string{"7", "99999", "1", "88888"}
	if len(hid) != len(want) {
		t.Fatalf("hidden = %v, want %v", hid, want)
	}
	for i, id := range want {
		if hid[i] != id {
			t.Errorf("hidden[%d] = %v, want %q", i, hid[i], id)
		}
	}
	// Hidden does not touch positions.
	if created["device_count"].(float64) != 2 {
		t.Errorf("device_count = %v, want 2", created["device_count"])
	}
	if _, ok := created["positions"].(map[string]any)["99999"]; ok {
		t.Errorf("hidden leaked into positions: %v", created["positions"])
	}

	// GET list and single return hidden + hidden_count.
	hiddenID := int(created["id"].(float64))
	code, list := boardReq(t, h, "GET", "/api/topology/boards", "")
	if code != 200 || list["count"].(float64) != 2 {
		t.Fatalf("list = %d %v", code, list)
	}
	boards := list["boards"].([]any)
	var bHidden, bPlain map[string]any
	for _, raw := range boards {
		m := raw.(map[string]any)
		if int(m["id"].(float64)) == hiddenID {
			bHidden = m
		} else {
			bPlain = m
		}
	}
	if bHidden == nil || bPlain == nil {
		t.Fatalf("list boards = %v", boards)
	}
	if bHidden["name"] != "隐藏面板" || bHidden["hidden_count"].(float64) != 4 {
		t.Errorf("listed board = %v", bHidden)
	}
	if hid := bHidden["hidden"].([]any); len(hid) != 4 || hid[1] != "99999" || hid[3] != "88888" {
		t.Errorf("listed hidden = %v", hid)
	}
	// Second board keeps its own empty hidden list (per-board independence).
	if hid, ok := bPlain["hidden"].([]any); !ok || len(hid) != 0 || bPlain["hidden_count"].(float64) != 0 {
		t.Errorf("second board hidden = %#v", bPlain["hidden"])
	}
	code, one := boardReq(t, h, "GET", fmt.Sprintf("/api/topology/boards/%d", hiddenID), "")
	if code != 200 || one["hidden_count"].(float64) != 4 || len(one["hidden"].([]any)) != 4 {
		t.Errorf("get hidden board = %d %v", code, one)
	}

	// PUT hidden only: replaces hidden, leaves name and positions untouched.
	hiddenPath := fmt.Sprintf("/api/topology/boards/%d", hiddenID)
	code, body := boardReq(t, h, "PUT", hiddenPath, `{"hidden":["1","2","1","77777"]}`)
	if code != 200 {
		t.Fatalf("put hidden = %d %v", code, body)
	}
	if body["name"] != "隐藏面板" || body["device_count"].(float64) != 2 {
		t.Errorf("hidden-only put changed other fields: %v", body)
	}
	pos := body["positions"].(map[string]any)
	if pos["7"].(map[string]any)["x"].(float64) != -120.25 {
		t.Errorf("positions lost on hidden put: %v", pos)
	}
	hid = body["hidden"].([]any)
	if len(hid) != 3 || hid[0] != "1" || hid[1] != "2" || hid[2] != "77777" || body["hidden_count"].(float64) != 3 {
		t.Errorf("updated hidden = %v count=%v", hid, body["hidden_count"])
	}

	// PUT other fields only keeps hidden.
	code, body = boardReq(t, h, "PUT", hiddenPath, `{"name":"改名"}`)
	if code != 200 || body["name"] != "改名" || len(body["hidden"].([]any)) != 3 {
		t.Errorf("rename lost hidden: %d %v", code, body)
	}
	// PUT null hidden is treated as omitted.
	code, body = boardReq(t, h, "PUT", hiddenPath, `{"hidden":null}`)
	if code != 200 || len(body["hidden"].([]any)) != 3 {
		t.Errorf("null hidden changed list: %d %v", code, body)
	}

	// PUT hidden:[] clears the list.
	code, body = boardReq(t, h, "PUT", hiddenPath, `{"hidden":[]}`)
	if code != 200 {
		t.Fatalf("clear hidden = %d %v", code, body)
	}
	if hid, ok := body["hidden"].([]any); !ok || len(hid) != 0 || body["hidden_count"].(float64) != 0 {
		t.Errorf("cleared hidden = %#v count=%v", body["hidden"], body["hidden_count"])
	}
	if body["name"] != "改名" || body["device_count"].(float64) != 2 {
		t.Errorf("clear hidden changed other fields: %v", body)
	}
}

func TestBoardsHiddenValidation(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()
	code, created := boardReq(t, h, "POST", "/api/topology/boards",
		`{"name":"校验","positions":{"7":{"x":0,"y":0}},"hidden":["7"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, created)
	}

	manyHidden := func(n int) string {
		parts := make([]string, 0, n)
		for i := 1; i <= n; i++ {
			parts = append(parts, fmt.Sprintf(`"%d"`, i))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}

	for _, tc := range []struct{ name, post, put string }{
		{"hidden object", `{"name":"a","hidden":{}}`, `{"hidden":{}}`},
		{"hidden string", `{"name":"a","hidden":"7"}`, `{"hidden":"7"}`},
		{"hidden number", `{"name":"a","hidden":7}`, `{"hidden":7}`},
		{"hidden bool", `{"name":"a","hidden":true}`, `{"hidden":true}`},
		{"hidden item number", `{"name":"a","hidden":[7]}`, `{"hidden":[7]}`},
		{"hidden item null", `{"name":"a","hidden":["7",null]}`, `{"hidden":["7",null]}`},
		{"hidden item object", `{"name":"a","hidden":[{"id":"7"}]}`, `{"hidden":[{"id":"7"}]}`},
		{"hidden item empty", `{"name":"a","hidden":[""]}`, `{"hidden":[""]}`},
		{"hidden item non-numeric", `{"name":"a","hidden":["abc"]}`, `{"hidden":["abc"]}`},
		{"hidden item zero", `{"name":"a","hidden":["0"]}`, `{"hidden":["0"]}`},
		{"hidden item negative", `{"name":"a","hidden":["-1"]}`, `{"hidden":["-1"]}`},
		{"hidden item leading zero", `{"name":"a","hidden":["07"]}`, `{"hidden":["07"]}`},
		{"hidden item decimal", `{"name":"a","hidden":["1.5"]}`, `{"hidden":["1.5"]}`},
		{"hidden item overflow", `{"name":"a","hidden":["99999999999999999999"]}`, `{"hidden":["99999999999999999999"]}`},
		{"hidden too many", fmt.Sprintf(`{"name":"a","hidden":%s}`, manyHidden(501)), fmt.Sprintf(`{"hidden":%s}`, manyHidden(501))},
	} {
		code, resp := boardReq(t, h, "POST", "/api/topology/boards", tc.post)
		msg, _ := resp["error"].(string)
		if code != http.StatusBadRequest || msg == "" {
			t.Errorf("post %s = %d %v, want 400 with Chinese error", tc.name, code, resp)
			continue
		}
		if !strings.Contains(msg, "hidden") {
			t.Errorf("post %s: error %q should mention hidden", tc.name, msg)
		}
		// Verify the message is Chinese (contains a CJK rune).
		chinese := false
		for _, r := range msg {
			if r >= 0x4e00 && r <= 0x9fff {
				chinese = true
				break
			}
		}
		if !chinese {
			t.Errorf("post %s: error %q is not Chinese", tc.name, msg)
		}
		// Same validation applies to PUT.
		code, putResp := boardReq(t, h, "PUT", "/api/topology/boards/1", tc.put)
		if code != http.StatusBadRequest || putResp["error"] == nil {
			t.Errorf("put %s = %d %v, want 400", tc.name, code, putResp)
		}
	}

	// 500 hidden ids is allowed (boundary); existing board was untouched by
	// failed validation.
	code, body := boardReq(t, h, "POST", "/api/topology/boards", fmt.Sprintf(`{"name":"满","hidden":%s}`, manyHidden(500)))
	if code != http.StatusCreated || body["hidden_count"].(float64) != 500 {
		t.Fatalf("500 hidden = %d count=%v", code, body["hidden_count"])
	}
	code, got := boardReq(t, h, "GET", "/api/topology/boards/1", "")
	if code != 200 || len(got["hidden"].([]any)) != 1 || got["hidden"].([]any)[0] != "7" {
		t.Errorf("failed validation mutated board: %v", got["hidden"])
	}
	// Hidden validation errors mention hidden; check a sample exact body.
	code, body = boardReq(t, h, "PUT", "/api/topology/boards/1", `{"hidden":["07"]}`)
	if code != http.StatusBadRequest || body["error"] != `hidden 中的设备 id 必须是正整数设备 id 字符串（收到 "07"）` {
		t.Errorf("leading zero error = %d %v", code, body)
	}
	code, body = boardReq(t, h, "PUT", "/api/topology/boards/1", `{"hidden":"x"}`)
	if code != http.StatusBadRequest || body["error"] != "hidden 必须是设备 id 字符串数组" {
		t.Errorf("type error = %d %v", code, body)
	}
	code, body = boardReq(t, h, "PUT", "/api/topology/boards/1", `{"hidden":[1]}`)
	if code != http.StatusBadRequest || body["error"] != "hidden 的每一项必须是设备 id 字符串" {
		t.Errorf("item type error = %d %v", code, body)
	}
	code, body = boardReq(t, h, "PUT", "/api/topology/boards/1", `{"hidden":["7",null]}`)
	if code != http.StatusBadRequest || body["error"] != "hidden 的每一项必须是设备 id 字符串" {
		t.Errorf("null item error = %d %v", code, body)
	}
	code, body = boardReq(t, h, "PUT", "/api/topology/boards/1", fmt.Sprintf(`{"hidden":%s}`, manyHidden(501)))
	if code != http.StatusBadRequest || body["error"] != "hidden 最多 500 项（当前 501 项）" {
		t.Errorf("too many error = %d %v", code, body)
	}
}

func TestBoardsFloatPrecision(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()
	// A body with numbers whose JSON encoding is non-trivial.
	code, body := boardReq(t, h, "POST", "/api/topology/boards",
		`{"name":"精度","positions":{"1":{"x":-0.125,"y":3.141592653589793}}}`)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, body)
	}
	p := body["positions"].(map[string]any)["1"].(map[string]any)
	if math.Abs(p["x"].(float64)-(-0.125)) > 1e-12 || math.Abs(p["y"].(float64)-3.141592653589793) > 1e-12 {
		t.Errorf("float precision lost: %v", p)
	}
}
