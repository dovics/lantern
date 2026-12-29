package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestFsListStatMkdirRenameDelete(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	sh := newTestSSHServer(t, "sshpass")
	id := a.createTestConnection(c, sh, "box", "sshpass")

	// Untrusted host key -> 409.
	resp := a.do(c, "GET", "/api/ssh/connections/"+itoa(id)+"/fs?path=/", nil, false)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("list untrusted = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	body := readJSONBody(t, resp)
	if body["code"] != "host_key_untrusted" || body["host_key_fingerprint"] != sh.Fingerprint() {
		t.Errorf("untrusted body = %v", body)
	}

	// trust_host_key=1 in the query accepts and persists.
	base := "/api/ssh/connections/" + itoa(id) + "/fs"
	q := "?path=" + enc(sh.Root) + "&trust_host_key=1"
	sh.writeFile("b.txt", []byte("bbb"))
	sh.writeFile("A.txt", []byte("a"))
	sh.writeFile("sub/c.txt", []byte("cc"))
	sh.mkdirAll("zilla")
	conn, _ := a.st.GetSSHConnection(t.Context(), id)
	if conn.HostKeyFingerprint != "" {
		t.Error("trust query should not persist before success")
	}
	resp = a.do(c, "GET", base+q, nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	list := readJSONBody(t, resp)
	if list["path"] != sh.Root || list["truncated"] != false {
		t.Errorf("list meta = %v", list)
	}
	entries := list["entries"].([]any)
	var names []string
	for _, e := range entries {
		m := e.(map[string]any)
		names = append(names, m["name"].(string))
		if m["is_dir"] == true && (m["name"] == "A.txt" || m["name"] == "b.txt") {
			t.Errorf("file marked dir: %v", m)
		}
		if m["name"] == "A.txt" && m["size"].(float64) != 1 {
			t.Errorf("size = %v", m["size"])
		}
	}
	// Dirs first: sub, zilla, then A.txt, b.txt (case-insensitive).
	want := []string{"sub", "zilla", "A.txt", "b.txt"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("entries order = %v, want %v", names, want)
	}
	conn, _ = a.st.GetSSHConnection(t.Context(), id)
	if conn.HostKeyFingerprint != sh.Fingerprint() {
		t.Errorf("fingerprint not persisted after trust: %q", conn.HostKeyFingerprint)
	}

	// Default dir used when path empty.
	if resp := a.do(c, "PUT", "/api/ssh/connections/"+itoa(id), map[string]any{"default_dir": sh.Root + "/sub"}, true); resp.StatusCode != http.StatusOK {
		t.Fatalf("set default_dir = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	resp = a.do(c, "GET", base, nil, false)
	list = readJSONBody(t, resp)
	if list["path"] != sh.Root+"/sub" || list["parent"] != sh.Root {
		t.Errorf("default dir list = path=%v parent=%v", list["path"], list["parent"])
	}
	if len(list["entries"].([]any)) != 1 || list["entries"].([]any)[0].(map[string]any)["name"] != "c.txt" {
		t.Errorf("default dir entries = %v", list["entries"])
	}

	// stat existing/missing.
	resp = a.do(c, "GET", base+"/stat?path="+enc(sh.Root+"/b.txt"), nil, false)
	st := readJSONBody(t, resp)
	if st["exists"] != true || st["is_dir"] != false || st["size"].(float64) != 3 {
		t.Errorf("stat file = %v", st)
	}
	resp = a.do(c, "GET", base+"/stat?path="+enc(sh.Root+"/nope"), nil, false)
	st = readJSONBody(t, resp)
	if st["exists"] != false {
		t.Errorf("stat missing = %v", st)
	}
	// NUL path rejected.
	resp = a.do(c, "GET", base+"/stat?path="+enc(sh.Root+"/a\x00b"), nil, false)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("NUL path stat = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	// List a file -> 400.
	resp = a.do(c, "GET", base+"?path="+enc(sh.Root+"/b.txt"), nil, false)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("list file = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// mkdir {path, dir}.
	resp = a.do(c, "POST", base+"/mkdir", map[string]any{"path": sh.Root, "dir": "newdir"}, true)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("mkdir = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	if mk := readJSONBody(t, resp); mk["path"] != sh.Root+"/newdir" {
		t.Errorf("mkdir path = %v", mk["path"])
	}
	if fi, err := os.Stat(sh.Root + "/newdir"); err != nil || !fi.IsDir() {
		t.Errorf("mkdir did not create dir: %v", err)
	}
	// mkdir existing -> 409 exists.
	resp = a.do(c, "POST", base+"/mkdir", map[string]any{"path": sh.Root, "dir": "newdir"}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("mkdir existing = %d, want 409", resp.StatusCode)
	}
	if b := readJSONBody(t, resp); b["code"] != "exists" {
		t.Errorf("mkdir existing code = %v", b["code"])
	}

	// rename conflict -> 409; ok.
	resp = a.do(c, "POST", base+"/rename", map[string]any{"from": sh.Root + "/b.txt", "to": sh.Root + "/A.txt"}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("rename onto existing = %d, want 409", resp.StatusCode)
	}
	if b := readJSONBody(t, resp); b["code"] != "exists" {
		t.Errorf("rename conflict code = %v", b["code"])
	}
	resp = a.do(c, "POST", base+"/rename", map[string]any{"from": sh.Root + "/b.txt", "to": sh.Root + "/c.txt"}, true)
	if resp.StatusCode != http.StatusOK || readJSONBody(t, resp)["ok"] != true {
		t.Fatalf("rename = %d", resp.StatusCode)
	}
	if _, err := os.Stat(sh.Root + "/c.txt"); err != nil {
		t.Errorf("renamed file missing: %v", err)
	}

	// delete non-empty dir without recursive -> 409; with recursive -> ok.
	resp = a.do(c, "POST", base+"/delete", map[string]any{"paths": []string{sh.Root + "/sub"}}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("delete non-empty = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()
	resp = a.do(c, "POST", base+"/delete", map[string]any{"paths": []string{sh.Root + "/sub", sh.Root + "/c.txt"}, "recursive": true}, true)
	if resp.StatusCode != http.StatusOK || readJSONBody(t, resp)["ok"] != true {
		t.Fatalf("delete recursive = %d", resp.StatusCode)
	}
	if _, err := os.Stat(sh.Root + "/sub"); !os.IsNotExist(err) {
		t.Errorf("sub should be gone: %v", err)
	}
	// Delete root rejected.
	resp = a.do(c, "POST", base+"/delete", map[string]any{"paths": []string{"/"}}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("delete root = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	// Empty paths -> 400.
	resp = a.do(c, "POST", base+"/delete", map[string]any{"paths": []string{}}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("delete empty = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestFsUploadDownloadRoundtrip(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	sh := newTestSSHServer(t, "sshpass")
	id := a.createTestConnection(c, sh, "box", "sshpass")
	a.trustConnectionHostKey(c, id, sh.Fingerprint())
	base := "/api/ssh/connections/" + itoa(id) + "/fs"
	sh.mkdirAll("up")

	payload := bytes.Repeat([]byte("LANtern-上传测试-"), 4096)
	sum := sha256.Sum256(payload)

	// Upload new file -> 201 {path, size}.
	req, _ := http.NewRequest("POST", a.ts.URL+base+"/upload?path="+enc(sh.Root+"/up")+"&name=data.bin", bytes.NewReader(payload))
	req.Header.Set("X-Lantern-Csrf", "1")
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	out := readJSONBody(t, resp)
	if out["path"] != sh.Root+"/up/data.bin" || int64(out["size"].(float64)) != int64(len(payload)) {
		t.Errorf("upload response = %v", out)
	}
	if got := sh.readFile("up/data.bin"); !bytes.Equal(got, payload) {
		t.Error("uploaded content mismatch")
	}

	// Upload again without overwrite -> 409 exists.
	req, _ = http.NewRequest("POST", a.ts.URL+base+"/upload?path="+enc(sh.Root+"/up")+"&name=data.bin", bytes.NewReader([]byte("x")))
	req.Header.Set("X-Lantern-Csrf", "1")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("upload conflict = %d, want 409", resp.StatusCode)
	}
	if b := readJSONBody(t, resp); b["code"] != "exists" {
		t.Errorf("conflict code = %v", b["code"])
	}
	// overwrite=1 replaces.
	small := []byte("replaced")
	req, _ = http.NewRequest("POST", a.ts.URL+base+"/upload?path="+enc(sh.Root+"/up")+"&name=data.bin&overwrite=1", bytes.NewReader(small))
	req.Header.Set("X-Lantern-Csrf", "1")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("overwrite upload = %d", resp.StatusCode)
	}
	resp.Body.Close()
	if got := sh.readFile("up/data.bin"); !bytes.Equal(got, small) {
		t.Errorf("overwritten content = %q", got)
	}
	// Re-upload full payload with overwrite for the download roundtrip.
	req, _ = http.NewRequest("POST", a.ts.URL+base+"/upload?path="+enc(sh.Root+"/up")+"&name=data.bin&overwrite=1", bytes.NewReader(payload))
	req.Header.Set("X-Lantern-Csrf", "1")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("re-upload = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Bad name / NUL rejected.
	req, _ = http.NewRequest("POST", a.ts.URL+base+"/upload?path="+enc(sh.Root+"/up")+"&name=a%2Fb", bytes.NewReader([]byte("x")))
	req.Header.Set("X-Lantern-Csrf", "1")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("upload bad name = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Download: headers + content roundtrip.
	resp = a.do(c, "GET", base+"/download?path="+enc(sh.Root+"/up/data.bin"), nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "filename*=UTF-8''data.bin") {
		t.Errorf("content-disposition = %q", cd)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("nosniff header = %q", resp.Header.Get("X-Content-Type-Options"))
	}
	if cl := resp.Header.Get("Content-Length"); cl != "0" && cl != itoa(int64(len(payload))) {
		t.Errorf("content-length = %q, want %d", cl, len(payload))
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if sha256.Sum256(data) != sum {
		t.Errorf("downloaded sha256 mismatch (%d vs %d bytes)", len(data), len(payload))
	}

	// UTF-8 filename in Content-Disposition is percent-encoded.
	sh.writeFile("up/报告 2026.txt", []byte("zh"))
	resp = a.do(c, "GET", base+"/download?path="+enc(sh.Root+"/up/报告 2026.txt"), nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download utf8 = %d", resp.StatusCode)
	}
	cd := resp.Header.Get("Content-Disposition")
	if !strings.Contains(cd, "filename*=UTF-8''%E6%8A%A5%E5%91%8A%202026.txt") {
		t.Errorf("utf8 disposition = %q", cd)
	}
	resp.Body.Close()

	// Directory download -> 400; missing -> 404.
	resp = a.do(c, "GET", base+"/download?path="+enc(sh.Root+"/up"), nil, false)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("download dir = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	resp = a.do(c, "GET", base+"/download?path="+enc(sh.Root+"/missing.bin"), nil, false)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("download missing = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()

	// One-shot credential via X-Ssh-Temp-Cred header on GET.
	resp = a.do(c, "POST", "/api/ssh/connections", map[string]any{
		"name": "temp", "host": mustHost(t, sh), "port": mustPort(t, sh), "username": "u",
	}, true)
	created := readJSONBody(t, resp)
	tid := int64(created["id"].(float64))
	a.trustConnectionHostKey(c, tid, sh.Fingerprint())
	tempHdr := base64.StdEncoding.EncodeToString([]byte(`{"password":"sshpass"}`))
	req, _ = http.NewRequest("GET", a.ts.URL+"/api/ssh/connections/"+itoa(tid)+"/fs?path="+enc(sh.Root), nil)
	req.Header.Set("X-Ssh-Temp-Cred", tempHdr)
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("temp cred fs list = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	resp.Body.Close()
	// Without temp cred -> 400.
	resp = a.do(c, "GET", "/api/ssh/connections/"+itoa(tid)+"/fs?path="+enc(sh.Root), nil, false)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("no cred fs list = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Upload streams a large body without Content-Length issues.
	big := bytes.Repeat([]byte("0123456789abcdef"), 128*1024) // 2 MiB
	req, _ = http.NewRequest("POST", a.ts.URL+base+"/upload?path="+enc(sh.Root+"/up")+"&name=big.bin", bytes.NewReader(big))
	req.Header.Set("X-Lantern-Csrf", "1")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("big upload = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	out = readJSONBody(t, resp)
	if int64(out["size"].(float64)) != int64(len(big)) {
		t.Errorf("big upload size = %v", out["size"])
	}
	if fi, err := os.Stat(sh.Root + "/up/big.bin"); err != nil || fi.Size() != int64(len(big)) {
		t.Errorf("big file stat = %v err=%v", fi, err)
	}
}

func enc(s string) string { return url.QueryEscape(s) }
