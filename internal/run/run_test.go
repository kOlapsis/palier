// Copyright 2026 Benjamin Touchard (Kolapsis)
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kolapsis/palier/internal/inventory"
	"github.com/kolapsis/palier/internal/plan"
	"github.com/kolapsis/palier/internal/store"
)

func TestDependencyOrder(t *testing.T) {
	st := &inventory.Stack{Services: []*inventory.Service{
		{Name: "outline", DependsOn: []string{"postgres", "redis"}},
		{Name: "postgres"},
		{Name: "redis"},
	}}
	if got := dependencyOrder(st, []string{"outline", "postgres"}); !reflect.DeepEqual(got, []string{"postgres", "outline"}) {
		t.Fatalf("order = %v", got)
	}
}

func TestCurrentImage(t *testing.T) {
	for in, want := range map[string]string{
		"docker.io/traefik/whoami:v1.10.1": "docker.io/traefik/whoami",
		"localhost:5000/app@sha256:abc":    "localhost:5000/app",
		"redis:6.2-alpine@sha256:84":       "redis",
	} {
		got, err := currentImage([]byte("services:\n  s:\n    image: "+in+"\n"), "s")
		if err != nil || got != want {
			t.Errorf("currentImage(%s) = %q %v", in, got, err)
		}
	}
}

func TestCompareSummaries(t *testing.T) {
	before := []string{"role outline", "database outline", "table outline.public.documents=3", "index outline.public.documents_pkey", "constraint outline.documents.documents_pkey"}
	after := []string{"role outline", "database outline", "table outline.public.documents=3"}
	if got := compareSummaries(before, after); got == "" {
		t.Fatal("missing index and constraint not seen")
	}
	if got := compareSummaries(before, before); got != "" {
		t.Fatalf("identical summaries differ: %s", got)
	}
	if got := summaryLine(before); got != "roles 1, databases 1, tables 1, rows 3, indexes 1, constraints 1" {
		t.Fatal(got)
	}
}

func TestSummarizeCountsRows(t *testing.T) {
	query := func(db, sql string) ([]string, error) {
		switch {
		case strings.HasPrefix(sql, "roles"):
			return []string{"app@%"}, nil
		case strings.HasPrefix(sql, "dbs"):
			return []string{"shop"}, nil
		case strings.HasPrefix(sql, "idx"):
			return []string{"orders.PRIMARY"}, nil
		}
		return nil, nil
	}
	counted := func(db string) ([]string, error) { return []string{"orders=3"}, nil }
	lines, err := summarize(query, "roles", "dbs", "", func(string) []string { return []string{"", "idx", "cons"} }, counted)
	if err != nil {
		t.Fatal(err)
	}
	if got := summaryLine(lines); got != "roles 1, databases 1, tables 1, rows 3, indexes 1, constraints 0" {
		t.Fatal(got, lines)
	}
}

func TestNewVolumeName(t *testing.T) {
	for _, c := range [][4]string{
		{"postgres-data", "postgres", "17.6", "postgres-data-17"},
		{"${DB_DATA_LOCATION}", "database", "16-vectorchord0.3.0-pgvectors0.2.0", "database-data-16-vectorchord0"},
		{"./postgres", "database", "16.2", "database-data-16"},
	} {
		if got := newVolumeName(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("newVolumeName(%q) = %q, want %q", c[0], got, c[3])
		}
	}
}

func TestDataMounts(t *testing.T) {
	s := &inventory.Service{Mounts: []inventory.Mount{
		{Type: "bind", Source: "/", Destination: "/rootfs"},
		{Type: "bind", Source: "/var/run/docker.sock", Destination: "/var/run/docker.sock"},
		{Type: "bind", Source: "/usr/share/zoneinfo", Destination: "/usr/share/zoneinfo"},
		{Type: "bind", Source: "/srv/traefik/logs", Destination: "/var/log/traefik"},
		{Type: "volume", Source: "gitlab_logs", Destination: "/var/log/gitlab"},
		{Type: "bind", Source: "/runner", Destination: "/etc/gitlab-runner"},
		{Type: "volume", Source: "tmp", Destination: "/tmp"},
		{Type: "volume", Source: "gitlab_data", Destination: "/var/opt/gitlab"},
	}}
	copies, bulk := dataMounts(s)
	var got []string
	for _, c := range copies {
		got = append(got, c.Mount.Source)
	}
	if want := []string{"/runner", "tmp", "gitlab_data"}; !slices.Equal(got, want) || len(bulk) > 0 || copies[2].Exclude != nil {
		t.Errorf("dataMounts = %v %v", copies, bulk)
	}
	gitlab := &inventory.Service{Image: "docker.io/gitlab/gitlab-ce", Mounts: []inventory.Mount{
		{Type: "bind", Source: "/app/gitlab/data/config", Destination: "/etc/gitlab"},
		{Type: "bind", Source: "/app/gitlab/data/data", Destination: "/var/opt/gitlab"},
		{Type: "bind", Source: "/app/gitlab/repos", Destination: "/var/opt/gitlab/git-data"},
	}}
	copies, bulk = dataMounts(gitlab)
	if len(copies) != 2 || copies[0].Exclude != nil || !slices.Contains(copies[1].Exclude, "git-data") || !slices.Contains(copies[1].Exclude, "gitlab-rails/shared/artifacts") || !slices.Equal(bulk, []string{"/var/opt/gitlab/git-data"}) {
		t.Errorf("gitlab dataMounts = %+v %v", copies, bulk)
	}
	labeled := &inventory.Service{Bulk: []string{"/downloads", "/data/library"}, Mounts: []inventory.Mount{
		{Type: "bind", Source: "/srv/downloads", Destination: "/downloads"},
		{Type: "bind", Source: "/srv/appdata", Destination: "/data"},
	}}
	copies, bulk = dataMounts(labeled)
	if len(copies) != 1 || copies[0].Mount.Destination != "/data" || !slices.Equal(copies[0].Exclude, []string{"library"}) || !slices.Equal(bulk, []string{"/downloads"}) {
		t.Errorf("palier.bulk dataMounts = %+v %v", copies, bulk)
	}
}

func TestAncestors(t *testing.T) {
	got := ancestors([]string{"git-data", "gitlab-rails/uploads", "gitlab-rails/shared/artifacts", "gitlab-ci/builds"})
	if want := []string{"gitlab-rails", "gitlab-rails/shared", "gitlab-ci"}; !slices.Equal(got, want) {
		t.Errorf("ancestors = %v, want %v", got, want)
	}
}

func TestCopyVerdict(t *testing.T) {
	const gib = 1 << 20
	for _, c := range []struct {
		out   string
		state bool
		skip  bool
	}{
		{"5242880 104857600 209715200", false, false},
		{"du: x: Permission denied\n5242880 104857600 209715200", false, false},
		{"31457280 104857600 209715200", false, true},
		{"31457280 104857600 209715200", true, false},
		{"31457280 40000000 209715200", true, true},
		{fmt.Sprint(gib, " ", 3*gib, " ", 8*gib), true, false},
		{fmt.Sprint(gib, " ", 2*gib, " ", 8*gib), true, true},
	} {
		why, err := copyVerdict(c.out, c.state)
		if err != nil || (why != "") != c.skip {
			t.Errorf("copyVerdict(%q, %v) = %q, %v", c.out, c.state, why, err)
		}
	}
	if _, err := copyVerdict("garbage", true); err == nil {
		t.Error("copyVerdict accepts garbage")
	}
}

func TestBackupPaths(t *testing.T) {
	if got := remotePath("offsite:palier/", "pgcoll", "postgres"); got != "offsite:palier/pgcoll/postgres" {
		t.Errorf("remotePath = %s", got)
	}
	if got := remotePath("minio:", "pgcoll", "postgres"); got != "minio:pgcoll/postgres" {
		t.Errorf("remotePath at the root = %s", got)
	}
	names := []string{"20261109T100000Z/", "notes/", "20261107T100000Z/", "20261108T100000Z/", "20261110T100000Z/"}
	if got := expired(names, 2); !reflect.DeepEqual(got, []string{"20261107T100000Z", "20261108T100000Z"}) {
		t.Errorf("expired = %v", got)
	}
	if got := expired(names, 7); got != nil {
		t.Errorf("expired with room left = %v", got)
	}
}

func TestLastBackups(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, r := range []struct {
		service, kind, err string
		run                int
	}{{"db", "dump", "", 1}, {"db", "dump", "refused", 2}, {"db", "volumes", "refused", 1}, {"db", "volumes", "", 2}, {"db", "dump", "", 3}, {"db", "dump", "refused", 4}, {"app", "volumes", "", 4}} {
		body := fmt.Sprintf(`{"service":%q,"kind":%q,"error":%q,"run":%d}`, r.service, r.kind, r.err, r.run)
		if _, err := db.Exec(`INSERT INTO backups (stack, service, kind, ok, body) VALUES ('s', ?, ?, ?, ?)`, r.service, r.kind, r.err == "", body); err != nil {
			t.Fatal(err)
		}
	}
	list, err := LastBackups(context.Background(), db, "s")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range list {
		got = append(got, fmt.Sprintf("%s %s %d %s", a.Service, a.Kind, a.Run, a.Error))
	}
	want := []string{"app volumes 4 ", "db dump 3 ", "db dump 4 refused", "db volumes 2 "}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestBetween(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	body := `{"steps":[{"changes":[{"service":"app","from":"1","to":"2"}]},{"changes":[{"service":"db","from":"15","to":"16"}]}]}`
	for i, started := range []string{"2026-10-31T23:59:59Z", "2026-11-01T00:00:00Z", "2026-11-30T23:59:59Z", "2026-12-01T00:00:00Z"} {
		if _, err := db.Exec(`INSERT INTO runs (id, stack, status, dry_run, author, plan, checkpoint, started) VALUES (?, 's', ?, 0, 'auto', ?, '{"step":1}', ?)`, i+1, RolledBack, body, started); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO backups (stack, service, kind, ok, body) VALUES ('s', 'db', 'dump', 1, ?)`, fmt.Sprintf(`{"service":"db","kind":"dump","run":%d}`, i+1)); err != nil {
			t.Fatal(err)
		}
	}
	from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	runs, err := Between(context.Background(), db, from, to)
	if err != nil || len(runs) != 2 || runs[0].ID != 3 || runs[1].ID != 2 || runs[0].ChangesApplied != 1 {
		t.Fatalf("runs %+v, %v", runs, err)
	}
	archives, err := BackupsBetween(context.Background(), db, from, to)
	if err != nil || len(archives) != 2 || archives[0].Run != 2 || archives[1].Run != 3 {
		t.Fatalf("archives %+v, %v", archives, err)
	}
}

func TestHoldPolicy(t *testing.T) {
	st := func(onFailure string) *inventory.Stack {
		return &inventory.Stack{Name: "s", Services: []*inventory.Service{{Name: "app", OnFailure: onFailure}}}
	}
	p := &plan.Plan{Steps: []plan.Step{{Changes: []plan.Change{{Service: "app", From: "1", To: "2"}}}}}
	for _, c := range []struct {
		label, fallback string
		want            bool
	}{
		{"", "rollback", false},
		{"", "hold", true},
		{"", "", false},
		{"hold", "rollback", true},
		{"rollback", "hold", false},
		{"sidecar", "hold", true},
		{"sidecar", "rollback", false},
	} {
		if got := holdPolicy(st(c.label), p, c.fallback); got != c.want {
			t.Errorf("holdPolicy(label %q, fallback %q) = %v, want %v", c.label, c.fallback, got, c.want)
		}
	}
	if holdPolicy(st("hold"), &plan.Plan{}, "rollback") {
		t.Errorf("a run that changes nothing holds nothing")
	}
}

func TestBeginRefusesHeld(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO runs (id, stack, status, dry_run, author, plan, started) VALUES (1, 's', ?, 0, 'auto', '{}', ?)`, Held, now()); err != nil {
		t.Fatal(err)
	}
	e := &Engine{DB: db}
	if _, err := e.Begin(context.Background(), "s", &plan.Plan{}, "me", false); !errors.Is(err, ErrHeld) {
		t.Errorf("Begin on a stack with a held run = %v, want ErrHeld", err)
	}
	if _, err := e.Begin(context.Background(), "other", &plan.Plan{}, "me", false); err != nil {
		t.Errorf("Begin on another stack = %v", err)
	}
	if _, err := db.Exec(`UPDATE runs SET status = ? WHERE id = 1`, RolledBack); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Begin(context.Background(), "s", &plan.Plan{}, "me", false); err != nil {
		t.Errorf("Begin once the run is rolled back = %v", err)
	}
}

func TestLoadHeld(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, r := range []struct {
		id     int
		status string
	}{{1, Held}, {2, RolledBack}} {
		if _, err := db.Exec(`INSERT INTO runs (id, stack, status, dry_run, author, plan, checkpoint, error, started) VALUES (?, 's', ?, 0, 'auto', ?, ?, 'step 1 failed', ?)`,
			r.id, r.status, `{"steps":[{"changes":[{"service":"app","from":"1","to":"2"}]}]}`, `{"step":1,"hold":true}`, now()); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{DB: db}
	if _, err := e.loadHeld(context.Background(), 2); err == nil || !strings.Contains(err.Error(), "not waiting for a decision") {
		t.Errorf("loadHeld on a rolled back run = %v, want a refusal", err)
	}
	d, err := e.loadHeld(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if d.cp.Step != 1 || !d.cp.Hold || d.cause.Error() != "step 1 failed" || len(d.plan.Steps) != 1 {
		t.Errorf("loadHeld = %+v", d)
	}
}

func TestCheckpointImages(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cp := func(imageID string) string {
		return fmt.Sprintf(`{"services":[{"name":"app","image":"docker.io/library/busybox","tag":"1.36.0","image_id":%q}]}`, imageID)
	}
	for _, r := range []struct {
		id         int64
		status     string
		checkpoint string
	}{
		{1, Held, cp("sha256:old")},
		{2, Running, cp("sha256:busy")},
		{3, Done, cp("sha256:done")},
		{4, Failed, cp("sha256:failed")},
		{5, Running, ""},
		{6, Held, "not json"},
	} {
		if _, err := db.Exec(`INSERT INTO runs (id, stack, status, dry_run, author, plan, checkpoint, started) VALUES (?, 's', ?, 0, 'auto', '{}', ?, ?)`,
			r.id, r.status, r.checkpoint, now()); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{DB: db}
	got, err := e.checkpointImages(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if want := []string{"sha256:busy", "sha256:old"}; !slices.Equal(got, want) {
		t.Errorf("checkpointImages = %v, want %v", got, want)
	}
	got, err = e.checkpointImages(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sha256:busy"}; !slices.Equal(got, want) {
		t.Errorf("checkpointImages without the run itself = %v, want %v", got, want)
	}
}
