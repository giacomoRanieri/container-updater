package db

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func strPtr(s string) *string {
	return &s
}

func TestSaveAndGetWorkload_WithAndWithoutTrackTag(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.sqlite")
	if err := Init(dbPath); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer DB.Close()

	now := time.Now().UTC().Truncate(time.Second)

	w1 := &Workload{
		ID:               "k8s:default:deploy:n8n:n8n",
		Name:             "n8n",
		NamespaceProject: "default",
		OrchestratorType: "kubernetes",
		CurrentImage:     "n8nio/n8n:2.48.7",
		CurrentDigest:    "abc123",
		TrackTag:         strPtr("stable"),
		UpdateStatus:     "up_to_date",
		Active:           true,
		LastCheckedAt:    &now,
	}
	if err := SaveWorkload(w1); err != nil {
		t.Fatalf("SaveWorkload w1 failed: %v", err)
	}

	w2 := &Workload{
		ID:               "k8s:default:deploy:authelia:authelia",
		Name:             "authelia",
		NamespaceProject: "default",
		OrchestratorType: "kubernetes",
		CurrentImage:     "authelia/authelia:4.39.28",
		CurrentDigest:    "def456",
		TrackTag:         nil,
		UpdateStatus:     "up_to_date",
		Active:           true,
		LastCheckedAt:    &now,
	}
	if err := SaveWorkload(w2); err != nil {
		t.Fatalf("SaveWorkload w2 failed: %v", err)
	}

	got1, err := GetWorkload(w1.ID)
	if err != nil || got1 == nil {
		t.Fatalf("GetWorkload w1 = (%v, %v)", got1, err)
	}
	if got1.TrackTag == nil || *got1.TrackTag != "stable" || !got1.Active || got1.RemovedAt != nil {
		t.Fatalf("w1 unexpected fields: %+v", got1)
	}

	got2, err := GetWorkload(w2.ID)
	if err != nil || got2 == nil {
		t.Fatalf("GetWorkload w2 = (%v, %v)", got2, err)
	}
	if got2.TrackTag != nil || !got2.Active {
		t.Fatalf("w2 unexpected fields: %+v", got2)
	}

	// Clearing TrackTag on update should persist nil
	w1.TrackTag = nil
	if err := SaveWorkload(w1); err != nil {
		t.Fatalf("SaveWorkload clear TrackTag failed: %v", err)
	}
	got1Cleared, err := GetWorkload(w1.ID)
	if err != nil || got1Cleared == nil {
		t.Fatalf("GetWorkload w1 cleared = (%v, %v)", got1Cleared, err)
	}
	if got1Cleared.TrackTag != nil {
		t.Fatalf("expected cleared TrackTag to be nil, got %q", *got1Cleared.TrackTag)
	}

	list, err := ListWorkloads()
	if err != nil {
		t.Fatalf("ListWorkloads failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListWorkloads len = %d, want 2", len(list))
	}
}

func TestInitMigratesLegacyWorkloadsTable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.sqlite")

	// Create legacy DB without track_tag, active, or removed_at columns
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	_, err = rawDB.Exec(`
		CREATE TABLE workloads (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			namespace_project TEXT NOT NULL,
			orchestrator_type TEXT NOT NULL,
			current_image TEXT NOT NULL,
			current_digest TEXT NOT NULL,
			new_image TEXT,
			new_digest TEXT,
			update_status TEXT NOT NULL DEFAULT 'up_to_date',
			last_checked_at DATETIME,
			last_updated_at DATETIME
		);
		INSERT INTO workloads (id, name, namespace_project, orchestrator_type, current_image, current_digest, update_status)
		VALUES ('k8s:default:deploy:legacy:legacy', 'legacy', 'default', 'kubernetes', 'nginx:1.25.0', 'sha256:111', 'up_to_date');
	`)
	if err != nil {
		t.Fatalf("seed legacy db: %v", err)
	}
	rawDB.Close()

	// Run Init which should migrate workloads cleanly without losing data
	if err := Init(dbPath); err != nil {
		t.Fatalf("Init migration failed: %v", err)
	}
	defer DB.Close()

	got, err := GetWorkload("k8s:default:deploy:legacy:legacy")
	if err != nil || got == nil {
		t.Fatalf("GetWorkload after migration = (%v, %v)", got, err)
	}
	if got.CurrentImage != "nginx:1.25.0" || got.TrackTag != nil || !got.Active || got.RemovedAt != nil {
		t.Fatalf("unexpected migrated workload: %+v", got)
	}

	// Verify writing TrackTag works post-migration
	got.TrackTag = strPtr("stable")
	if err := SaveWorkload(got); err != nil {
		t.Fatalf("SaveWorkload post-migration failed: %v", err)
	}
	reloaded, err := GetWorkload(got.ID)
	if err != nil || reloaded == nil || reloaded.TrackTag == nil || *reloaded.TrackTag != "stable" || !reloaded.Active {
		t.Fatalf("expected persisted TrackTag 'stable' and Active=true post-migration, got %+v (err=%v)", reloaded, err)
	}
}

func TestDeactivateMissingWorkloads_PreservesHistoryAndReactivates(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "reconcile.sqlite")
	if err := Init(dbPath); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer DB.Close()

	now := time.Now().UTC().Truncate(time.Second)

	k8sKeep := &Workload{
		ID:               "k8s:default:deploy:kept:app",
		Name:             "kept",
		NamespaceProject: "default",
		OrchestratorType: "kubernetes",
		CurrentImage:     "nginx:1.27.0",
		CurrentDigest:    "aaa",
		UpdateStatus:     "up_to_date",
		Active:           true,
		LastCheckedAt:    &now,
	}
	k8sGone := &Workload{
		ID:               "k8s:default:deploy:wireguard:wireguard",
		Name:             "wireguard",
		NamespaceProject: "default",
		OrchestratorType: "kubernetes",
		CurrentImage:     "lscr.io/linuxserver/wireguard:latest",
		CurrentDigest:    "bbb",
		UpdateStatus:     "failed",
		Active:           true,
		LastCheckedAt:    &now,
	}
	composeKeep := &Workload{
		ID:               "docker-1234567890ab",
		Name:             "caddy",
		NamespaceProject: "home",
		OrchestratorType: "compose",
		CurrentImage:     "caddy:2.8.4",
		CurrentDigest:    "ccc",
		UpdateStatus:     "up_to_date",
		Active:           true,
		LastCheckedAt:    &now,
	}

	for _, w := range []*Workload{k8sKeep, k8sGone, composeKeep} {
		if err := SaveWorkload(w); err != nil {
			t.Fatalf("SaveWorkload %s failed: %v", w.ID, err)
		}
	}

	// Attach historical update job to k8sGone to verify soft-hide preserves history
	job := &UpdateJob{
		ID:         "job-history-1",
		WorkloadID: k8sGone.ID,
		Status:     "completed",
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := SaveUpdateJob(job); err != nil {
		t.Fatalf("SaveUpdateJob failed: %v", err)
	}

	removedAt := now.Add(5 * time.Minute)
	affected, err := DeactivateMissingWorkloads("kubernetes", []string{k8sKeep.ID}, removedAt)
	if err != nil {
		t.Fatalf("DeactivateMissingWorkloads failed: %v", err)
	}
	if affected != 1 {
		t.Fatalf("affected = %d, want 1", affected)
	}

	// Default ListWorkloads excludes k8sGone
	activeList, err := ListWorkloads()
	if err != nil {
		t.Fatalf("ListWorkloads failed: %v", err)
	}
	if len(activeList) != 2 {
		t.Fatalf("activeList len = %d, want 2", len(activeList))
	}
	for _, w := range activeList {
		if w.ID == k8sGone.ID {
			t.Fatalf("expected %s to be excluded from default ListWorkloads", k8sGone.ID)
		}
	}

	// ListWorkloadsWithOptions(true) includes k8sGone with Active=false and RemovedAt set
	allList, err := ListWorkloadsWithOptions(true)
	if err != nil {
		t.Fatalf("ListWorkloadsWithOptions(true) failed: %v", err)
	}
	if len(allList) != 3 {
		t.Fatalf("allList len = %d, want 3", len(allList))
	}

	goneReloaded, err := GetWorkload(k8sGone.ID)
	if err != nil || goneReloaded == nil {
		t.Fatalf("GetWorkload(k8sGone) = (%v, %v)", goneReloaded, err)
	}
	if goneReloaded.Active {
		t.Fatalf("expected k8sGone.Active = false")
	}
	if goneReloaded.RemovedAt == nil {
		t.Fatalf("expected k8sGone.RemovedAt to be populated")
	}

	// Update job history must still exist
	savedJob, err := GetUpdateJob(job.ID)
	if err != nil || savedJob == nil {
		t.Fatalf("expected update job history to be preserved, got (%v, %v)", savedJob, err)
	}

	// Empty activeIDs deactivates remaining kubernetes workloads without touching compose
	affected, err = DeactivateMissingWorkloads("kubernetes", nil, removedAt.Add(time.Minute))
	if err != nil {
		t.Fatalf("DeactivateMissingWorkloads(empty) failed: %v", err)
	}
	if affected != 1 {
		t.Fatalf("affected on empty activeIDs = %d, want 1", affected)
	}
	activeList, err = ListWorkloads()
	if err != nil {
		t.Fatalf("ListWorkloads after full k8s deactivation failed: %v", err)
	}
	if len(activeList) != 1 || activeList[0].ID != composeKeep.ID {
		t.Fatalf("expected only compose workload active, got %+v", activeList)
	}

	// Re-enabling k8sGone clears RemovedAt and restores it in ListWorkloads
	k8sGone.Active = true
	k8sGone.RemovedAt = nil
	if err := SaveWorkload(k8sGone); err != nil {
		t.Fatalf("SaveWorkload reactivate failed: %v", err)
	}
	reactivated, err := GetWorkload(k8sGone.ID)
	if err != nil || reactivated == nil || !reactivated.Active || reactivated.RemovedAt != nil {
		t.Fatalf("expected reactivated workload with Active=true and RemovedAt=nil, got %+v (err=%v)", reactivated, err)
	}
}
