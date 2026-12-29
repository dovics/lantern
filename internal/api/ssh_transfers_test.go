package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
)

func TestTransfersAdmissionErrorsAndList(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	src := newTestSSHServer(t, "sshpass")
	dst := newTestSSHServer(t, "sshpass")
	srcID := a.createTestConnection(c, src, "src", "sshpass")
	dstID := a.createTestConnection(c, dst, "dst", "sshpass")
	a.trustConnectionHostKey(c, srcID, src.Fingerprint())
	a.trustConnectionHostKey(c, dstID, dst.Fingerprint())
	src.writeFile("a.bin", bytes.Repeat([]byte("a"), 1000))

	// Same connection + same path -> 400.
	resp := a.do(c, "POST", "/api/ssh/transfers", map[string]any{
		"src_connection_id": srcID, "src_path": src.Root + "/a.bin",
		"dst_connection_id": srcID, "dst_path": src.Root + "/a.bin", "mode": "copy",
	}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("same path = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Connection without saved secret -> 400 with the spec message.
	resp = a.do(c, "POST", "/api/ssh/connections", map[string]any{
		"name": "nocr", "host": mustHost(t, dst), "port": mustPort(t, dst), "username": "u",
	}, true)
	nocrID := int64(readJSONBody(t, resp)["id"].(float64))
	a.trustConnectionHostKey(c, nocrID, dst.Fingerprint())
	resp = a.do(c, "POST", "/api/ssh/transfers", map[string]any{
		"src_connection_id": srcID, "src_path": src.Root + "/a.bin",
		"dst_connection_id": nocrID, "dst_path": dst.Root + "/b.bin",
	}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("no secret = %d, want 400", resp.StatusCode)
	}
	if b := readJSONBody(t, resp); b["error"] != "设备间传输需要已保存凭据的连接" {
		t.Errorf("no secret error = %v", b["error"])
	}

	// Missing source -> error before starting.
	resp = a.do(c, "POST", "/api/ssh/transfers", map[string]any{
		"src_connection_id": srcID, "src_path": src.Root + "/missing.bin",
		"dst_connection_id": dstID, "dst_path": dst.Root + "/b.bin",
	}, true)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("missing source = %d body=%s", resp.StatusCode, readBodyString(resp))
	} else {
		resp.Body.Close()
	}

	// Destination exists without overwrite -> 409 exists.
	dst.writeFile("exists.bin", []byte("old"))
	resp = a.do(c, "POST", "/api/ssh/transfers", map[string]any{
		"src_connection_id": srcID, "src_path": src.Root + "/a.bin",
		"dst_connection_id": dstID, "dst_path": dst.Root + "/exists.bin",
	}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("exists = %d, want 409", resp.StatusCode)
	}
	if b := readJSONBody(t, resp); b["code"] != "exists" {
		t.Errorf("exists code = %v", b["code"])
	}

	// Untrusted destination host key -> 409 host_key_untrusted (reset fingerprint).
	if err := a.st.UpdateSSHConnectionHostKey(t.Context(), dstID, "", ""); err != nil {
		t.Fatal(err)
	}
	resp = a.do(c, "POST", "/api/ssh/transfers", map[string]any{
		"src_connection_id": srcID, "src_path": src.Root + "/a.bin",
		"dst_connection_id": dstID, "dst_path": dst.Root + "/c.bin",
	}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("untrusted dst = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	b := readJSONBody(t, resp)
	if b["code"] != "host_key_untrusted" || b["host_key_fingerprint"] != dst.Fingerprint() {
		t.Errorf("untrusted dst body = %v", b)
	}
	// trust_dst_host_key:true accepts and persists.
	resp = a.do(c, "POST", "/api/ssh/transfers", map[string]any{
		"src_connection_id": srcID, "src_path": src.Root + "/a.bin",
		"dst_connection_id": dstID, "dst_path": dst.Root + "/c.bin", "trust_dst_host_key": true,
	}, true)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("trusted transfer = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	created := readJSONBody(t, resp)
	tid := int64(created["transfer_id"].(float64))
	if created["status"] != "running" || created["kind"] != "file" {
		t.Errorf("create response = %v", created)
	}
	conn, _ := a.st.GetSSHConnection(t.Context(), dstID)
	if conn.HostKeyFingerprint != dst.Fingerprint() {
		t.Errorf("dst fingerprint not persisted: %q", conn.HostKeyFingerprint)
	}

	// Wait for completion by polling GET /api/ssh/transfers.
	waitTransfer := func(id int64) map[string]any {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			resp := a.do(c, "GET", "/api/ssh/transfers?limit=20", nil, false)
			var list struct {
				Transfers []map[string]any `json:"transfers"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&list)
			resp.Body.Close()
			for _, t2 := range list.Transfers {
				if int64(t2["id"].(float64)) == id && t2["status"] != "running" {
					return t2
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("transfer %d did not finish", id)
		return nil
	}
	final := waitTransfer(tid)
	if final["status"] != "done" || final["error"] != "" || final["src_connection_name"] != "src" || final["dst_connection_name"] != "dst" {
		t.Errorf("final transfer = %v", final)
	}
	if final["direction"] != "copy" || final["kind"] != "file" || final["transferred_bytes"].(float64) != 1000 || final["total_bytes"].(float64) != 1000 {
		t.Errorf("transfer fields = %v", final)
	}
	if !bytes.Equal(dst.readFile("c.bin"), bytes.Repeat([]byte("a"), 1000)) {
		t.Error("copied content mismatch")
	}

	// Cancel a finished transfer -> 409 任务已结束.
	resp = a.do(c, "POST", "/api/ssh/transfers/"+itoa(tid)+"/cancel", map[string]any{}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("cancel finished = %d, want 409", resp.StatusCode)
	} else if b := readBodyString(resp); b != "" && !bytes.Contains([]byte(b), []byte("任务已结束")) {
		t.Errorf("cancel finished body = %s", b)
	}
	// Delete a finished transfer -> 204; unknown -> 404.
	resp = a.do(c, "DELETE", "/api/ssh/transfers/"+itoa(tid), nil, true)
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("delete finished = %d, want 204", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	resp = a.do(c, "DELETE", "/api/ssh/transfers/"+itoa(tid), nil, true)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("delete missing = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

func TestTransfersDuplicateConcurrencyAndSSE(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	src := newTestSSHServer(t, "sshpass")
	dst := newTestSSHServer(t, "sshpass")
	srcID := a.createTestConnection(c, src, "src", "sshpass")
	dstID := a.createTestConnection(c, dst, "dst", "sshpass")
	a.trustConnectionHostKey(c, srcID, src.Fingerprint())
	a.trustConnectionHostKey(c, dstID, dst.Fingerprint())
	src.writeFile("big.bin", bytes.Repeat([]byte("z"), 64*1024))

	// Subscribe to SSE events on the notification center.
	events, cancel := a.center.Subscribe()
	defer cancel()

	// Duplicate running record -> 409 相同传输正在进行中.
	sid, did := srcID, dstID
	if _, err := a.st.CreateSSHTransfer(t.Context(), store.SSHTransfer{
		ConnectionID: &sid, Direction: "copy", SrcKind: "sftp", SrcConnectionID: &sid, SrcPath: src.Root + "/big.bin",
		DstKind: "sftp", DstConnectionID: &did, DstPath: dst.Root + "/dup.bin", Kind: "file",
	}); err != nil {
		t.Fatal(err)
	}
	resp := a.do(c, "POST", "/api/ssh/transfers", map[string]any{
		"src_connection_id": srcID, "src_path": src.Root + "/big.bin",
		"dst_connection_id": dstID, "dst_path": dst.Root + "/dup.bin",
	}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate = %d, want 409", resp.StatusCode)
	}
	if b := readJSONBody(t, resp); b["error"] != "相同传输正在进行中" {
		t.Errorf("duplicate error = %v", b["error"])
	}
	// DELETE a running record -> 409.
	list, _ := a.st.ListSSHTransfers(t.Context(), 5)
	runningID := list[0].ID
	resp = a.do(c, "DELETE", "/api/ssh/transfers/"+itoa(runningID), nil, true)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("delete running = %d, want 409", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	// Cancel a running row with no active goroutine -> 409 (marked failed).
	resp = a.do(c, "POST", "/api/ssh/transfers/"+itoa(runningID)+"/cancel", map[string]any{}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("cancel orphan = %d, want 409", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	// Deleting it now (failed) works.
	resp = a.do(c, "DELETE", "/api/ssh/transfers/"+itoa(runningID), nil, true)
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("delete failed = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Start a real transfer; verify SSE ssh_transfer terminal event is emitted.
	resp = a.do(c, "POST", "/api/ssh/transfers", map[string]any{
		"src_connection_id": srcID, "src_path": src.Root + "/big.bin",
		"dst_connection_id": dstID, "dst_path": dst.Root + "/ok.bin",
	}, true)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	tid := int64(readJSONBody(t, resp)["transfer_id"].(float64))
	sawDone := false
	deadline := time.After(5 * time.Second)
	for !sawDone {
		select {
		case ev := <-events:
			if ev.Type != notify.EventSSHTransfer {
				continue
			}
			m, _ := ev.Payload.(map[string]any)
			if int64(m["transfer_id"].(int64)) == tid || toInt64(m["transfer_id"]) == tid {
				if m["status"] == "done" {
					sawDone = true
					if toInt64(m["transferred_bytes"]) != int64(64*1024) || m["finished_at"] == nil {
						t.Errorf("done event payload = %v", m)
					}
				}
			}
		case <-deadline:
			t.Fatal("did not receive ssh_transfer done SSE event")
		}
	}

	// Global concurrency limit (2): occupy both slots via the manager's active map.
	a.srv.transfers.SetTestActiveSlots(2)
	resp = a.do(c, "POST", "/api/ssh/transfers", map[string]any{
		"src_connection_id": srcID, "src_path": src.Root + "/big.bin",
		"dst_connection_id": dstID, "dst_path": dst.Root + "/third.bin",
	}, true)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("concurrency limit = %d, want 429", resp.StatusCode)
	}
	if b := readJSONBody(t, resp); b["error"] != "传输任务过多" {
		t.Errorf("429 error = %v", b["error"])
	}
	a.srv.transfers.SetTestActiveSlots(0)
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}
