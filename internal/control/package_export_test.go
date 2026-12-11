package control

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testAppPackageExports(t *testing.T, q *request, user string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	id := uuid.NewString()
	root := t.TempDir()
	t.Setenv("DATA_DIR", root)
	dir := filepath.Join(root, "app-transfers")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Header from the frozen Node createCipheriv protocol under the fixture installation key.
	header, err := hex.DecodeString("56455941505030310404040404040404040404044f026241147363c0f512954039b6a370f7173d64bdd6943c7a850932fd5597240551c6eed68dd56a34fdae0fc6167677030303030303030303030303")
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("opaque encrypted package payload with its trailing tag")
	if err = os.WriteFile(filepath.Join(dir, id+".veyapp"), append(header, payload...), 0600); err != nil {
		t.Fatal(err)
	}
	summary := `{"containers":[{"name":"app","image":"pkg:1","ports":[{"port":"80/tcp","host":"8080","ip":"127.0.0.1"}],"mounts":[{"kind":"bind","source":"/private/host/path","target":"/app","rw":false}]}],"volumes":[]}`
	if _, err = q.exec("insert into docker_app_packages(id,name,bytes,signature,actor_id,summary_json,created_at) values(?,'portable',?,'UNSIGNED',?,?,1)", id, len(header)+len(payload), user, summary); err != nil {
		t.Fatal(err)
	}
	base := "app-transfers/packages"
	var listed struct{ Data []object }
	if err = json.Unmarshal(call("GET", base, nil, 200).Body.Bytes(), &listed); err != nil || len(listed.Data) != 1 || listed.Data[0]["created_at"] != float64(1) {
		t.Fatal(listed, err)
	}
	base += "/" + id
	if field(data(call("GET", base, nil, 200)), "name") != "portable" {
		t.Fatal("missing package detail")
	}
	text := field(data(call("GET", base+"/compose", nil, 200)), "text")
	if strings.Contains(text, "/private/host/path") || !strings.Contains(text, "REQUIRES_TARGET_MAPPING") || !strings.Contains(text, "127.0.0.1") {
		t.Fatal(text)
	}
	call("POST", base+"/export", object{"key": "short"}, 400)
	key := bytes.Repeat([]byte{0x35}, 32)
	ticket := field(data(call("POST", base+"/export", object{"key": hex.EncodeToString(key)}, 201)), "ticket")
	if _, err := q.api.packageTickets.consume(id, uuid.NewString(), ticket); err == nil {
		t.Fatal("ticket accepted for another user")
	}
	call("GET", "app-transfers/packages/"+uuid.NewString()+"/download/"+ticket, nil, 404)
	path := base + "/download/" + ticket
	res := call("GET", path, nil, 200)
	b := res.Body.Bytes()
	if res.Header().Get("Content-Type") != "application/octet-stream" || len(b) != len(header)+len(payload) || !bytes.Equal(b[68:80], header[68:]) || !bytes.Equal(b[80:], payload) {
		t.Fatal("incompatible export")
	}
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	plain, err := aead.Open(nil, b[8:20], b[20:68], b[:8])
	if err != nil || !bytes.Equal(plain, bytes.Repeat([]byte{2}, 32)) {
		t.Fatal("recovery key cannot unlock export", err)
	}
	call("GET", path, nil, 404)
	if _, err = q.exec("delete from docker_app_packages where id=?", id); err != nil {
		t.Fatal(err)
	}
}
