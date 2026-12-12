package release

import (
	"errors"
	"io/fs"
	"net"
	"testing"

	"github.com/pkg/sftp"
)

func TestActivate(t *testing.T) {
	a, b := net.Pipe()
	server := sftp.NewRequestServer(a, sftp.InMemHandler())
	go server.Serve()
	client, err := sftp.NewClientPipe(b, b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); server.Close() })
	const root = "/srv/site"
	const first = "2ff1664d-ecba-4552-b89b-a0f42088d00a"
	const second = "642b349e-f8bb-4ef4-84d6-136c98b7b3d1"
	const owner = first + ":" + second + ":" + first
	for _, v := range []string{first, second} {
		if err := client.MkdirAll(root + "/releases/" + v); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := client.Create(root + "/.veyops-managed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = marker.Write([]byte(owner)); err != nil {
		t.Fatal(err)
	}
	if err = marker.Close(); err != nil {
		t.Fatal(err)
	}
	empty, old := "", first
	requireCurrent := func(want string) {
		t.Helper()
		version, err := Observe(client, root, owner)
		if err != nil || version != want {
			t.Fatalf("observed %q, %v", version, err)
		}
		got, err := client.ReadLink(root + "/current")
		if err != nil || got != "releases/"+want {
			t.Fatalf("current = %q, %v", got, err)
		}
	}
	if err := Activate(client, root, owner, first, &old); err == nil {
		t.Fatal("accepted missing previous version")
	}
	if err := Check(client, root, owner, first, &empty); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Lstat(root + "/current"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("preflight changed current: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := Activate(client, root, owner, first, &empty); err != nil {
			t.Fatal(err)
		}
		requireCurrent(first)
	}
	if err := Activate(client, root, owner, second, &empty); err == nil {
		t.Fatal("accepted unexpected current version")
	}
	if err := Activate(client, root, second+":"+second+":"+first, second, &old); err == nil {
		t.Fatal("accepted another scope")
	}
	requireCurrent(first)
	if err := Activate(client, root, owner, second, &old); err != nil {
		t.Fatal(err)
	}
	requireCurrent(second)
	const other = "c14141a3-7d54-4ecf-ac5c-f754ae511920"
	if err := client.Symlink(root+"/releases/"+first, root+"/releases/"+other); err != nil {
		t.Fatal(err)
	}
	if err := Activate(client, root, owner, other, nil); err == nil {
		t.Fatal("accepted symlink as release directory")
	}
	requireCurrent(second)
	if _, err := Observe(client, root, second+":"+second+":"+first); err == nil {
		t.Fatal("observed foreign owner")
	}
	if err := client.RemoveDirectory(root + "/releases/" + second); err != nil {
		t.Fatal(err)
	}
	if _, err := Observe(client, root, owner); err == nil {
		t.Fatal("observed a missing release directory")
	}

}
