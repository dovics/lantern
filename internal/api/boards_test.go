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
