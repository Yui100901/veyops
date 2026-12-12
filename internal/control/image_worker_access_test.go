package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/distribution/reference"
)

// Exercise the persisted HTTP snapshot and the worker's execution checks on
// both stores. A rotation must invalidate a queued push even if its ID is kept.
func TestImageWorkerBindings(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := setupImageHTTP(t, driver, location)
		q := f.q
		rotate := func(password string) {
			t.Helper()
			secret, err := q.api.Vault.Seal(map[string]string{"username": "runner", "password": password})
			if err != nil {
				t.Fatal(err)
			}
			f.put(t, `insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at)
				values('reg','registry','DOCKER_REGISTRY',?,?,?,'u',0,0)
				on conflict(id) do update set ciphertext=excluded.ciphertext,nonce=excluded.nonce,auth_tag=excluded.auth_tag`, secret.Ciphertext, secret.Nonce, secret.Tag)
		}
		rotate("private-original")
		f.put(t, "update registries set credential_id='reg' where id=?", f.registry)
		plan := fleetPreview{SourceRegistry: f.registry}
		old, err := plan.registries(q)
		if err != nil {
			t.Fatal(err)
		}
		ref := "example.org/shop:v1"
		image := object{"serverId": f.server, "imageId": f.id, "reference": ref}
		body := object{"operation": "PUSH", "images": []object{image}, "registryId": f.registry}
		submit := func() object {
			t.Helper()
			response := f.post(t, "operations", "application/json", strings.NewReader(encode(body)), 201)
			return obj(items(response["tasks"])[0])
		}
		task := submit()
		m := f.load(t, task)
		named, err := reference.ParseNormalizedNamed(ref)
		if err != nil {
			t.Fatal(err)
		}
		if m.Registry == nil || m.Registry.CredentialRevision == "" {
			t.Fatal("missing credential revision")
		}
		if auth, err := q.imageRegistryAuth(m, named); err != nil || auth == "" {
			t.Fatal("valid credentials rejected", err)
		}
		rotate("private-rotated")
		if auth, err := q.imageRegistryAuth(m, named); err == nil || auth != "" {
			t.Fatal("old operation accepted new credentials")
		}
		current, err := plan.registries(q)
		if err != nil || old.pins() == current.pins() || current.source.password != "private-rotated" {
			t.Fatal("fleet credentials did not change with their pin", err)
		}
		fresh := f.load(t, submit())
		if _, err := q.imageRegistryAuth(fresh, named); err != nil {
			t.Fatal(err)
		}
		fresh.Registry.CredentialRevision = ""
		if _, err := q.imageRegistryAuth(fresh, named); err == nil {
			t.Fatal("legacy authenticated task needs a new confirmation")
		}

		job := &taskworker.Job{ID: field(task, "id"), Owner: "test", Attempt: 1}
		f.put(t, "update tasks set status='RUNNING',lease_owner=?,lease_expires_at=?,attempt_count=? where id=?", job.Owner, now()+60000, job.Attempt, job.ID)
		targets, err := q.sshTargets([]string{f.server, f.dest})
		if err != nil {
			t.Fatal(err)
		}
		check := func(want bool) {
			t.Helper()
			if err := q.imageJobAccess(job, targets...); (err == nil) != want {
				t.Fatalf("expected access %v, got %v", want, err)
			}
		}
		check(true)
		f.put(t, "update users set role='VIEWER' where id='u'")
		check(false)
		f.put(t, "update users set role='ADMIN', must_change_password=1 where id='u'")
		check(false)
		f.put(t, "update users set must_change_password=0, status='DISABLED' where id='u'")
		check(false)
		f.put(t, "update users set status='ACTIVE' where id='u'")
		check(true)
		f.put(t, "update servers set username='changed' where id=?", f.server)
		check(false)
		f.put(t, "update servers set username='ops' where id=?", f.server)
		check(true)
		f.put(t, "update tasks set lease_expires_at=0 where id=?", job.ID)
		check(false)
	})
}
