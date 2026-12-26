package monitor

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"container-updater/backend/internal/db"
)

func TestRunCheck_ReconcilesRemovedAndDisabledWorkloads(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "scheduler.sqlite")
	if err := db.Init(dbPath); err != nil {
		t.Fatalf("db.Init failed: %v", err)
	}
	defer db.DB.Close()

	now := time.Now().UTC().Truncate(time.Second)
	lastUpdated := now.Add(-24 * time.Hour)

	makeK8s := func(id, name string) *db.Workload {
		return &db.Workload{
			ID:               id,
			Name:             name,
			NamespaceProject: "default",
			OrchestratorType: "kubernetes",
			CurrentImage:     "nginx:1.27.0",
			CurrentDigest:    "sha256:111",
			UpdateStatus:     "up_to_date",
			Active:           true,
			LastCheckedAt:    &now,
		}
	}
	makeCompose := func(id, name string) *db.Workload {
		return &db.Workload{
			ID:               id,
			Name:             name,
			NamespaceProject: "home",
			OrchestratorType: "compose",
			CurrentImage:     "caddy:2.8.4",
			CurrentDigest:    "sha256:222",
			UpdateStatus:     "up_to_date",
			Active:           true,
			LastCheckedAt:    &now,
		}
	}

	var currentK8s []*db.Workload
	var k8sErr error
	var currentDocker []*db.Workload
	var dockerErr error

	sched := &MonitorScheduler{
		listK8sWorkloads: func(ctx context.Context) ([]*db.Workload, error) {
			if k8sErr != nil {
				return nil, k8sErr
			}
			out := make([]*db.Workload, len(currentK8s))
			for i, w := range currentK8s {
				cp := *w
				out[i] = &cp
			}
			return out, nil
		},
		listDockerWorkloads: func(ctx context.Context) ([]*db.Workload, error) {
			if dockerErr != nil {
				return nil, dockerErr
			}
			out := make([]*db.Workload, len(currentDocker))
			for i, w := range currentDocker {
				cp := *w
				out[i] = &cp
			}
			return out, nil
		},
		checkWorkload: func(ctx context.Context, w *db.Workload) (bool, error) {
			checked := time.Now().UTC()
			w.LastCheckedAt = &checked
			w.UpdateStatus = "up_to_date"
			return false, nil
		},
	}

	w1 := makeK8s("k8s:default:deploy:app:app", "app")
	w2 := makeK8s("k8s:timemachine:deploy:timemachine-samba:samba", "timemachine-samba")
	w2.NamespaceProject = "timemachine"
	c1 := makeCompose("docker-abcdef123456", "caddy")

	// Seed w2 with LastUpdatedAt and an update_jobs history entry
	w2Seed := *w2
	w2Seed.LastUpdatedAt = &lastUpdated
	if err := db.SaveWorkload(&w2Seed); err != nil {
		t.Fatalf("seed w2 failed: %v", err)
	}
	if err := db.SaveUpdateJob(&db.UpdateJob{
		ID:         "job-samba-1",
		WorkloadID: w2.ID,
		Status:     "completed",
		CreatedAt:  lastUpdated,
		UpdatedAt:  lastUpdated,
	}); err != nil {
		t.Fatalf("seed update_job failed: %v", err)
	}

	// 1. Initial scan: all three discovered and active
	currentK8s = []*db.Workload{w1, w2}
	currentDocker = []*db.Workload{c1}
	sched.RunCheck(context.Background())

	active, err := db.ListWorkloads()
	if err != nil {
		t.Fatalf("ListWorkloads failed: %v", err)
	}
	if len(active) != 3 {
		t.Fatalf("initial active len = %d, want 3", len(active))
	}

	// 2. w2 disappears (deleted or container-updater.enable="false") -> soft-hidden
	currentK8s = []*db.Workload{w1}
	sched.RunCheck(context.Background())

	active, err = db.ListWorkloads()
	if err != nil {
		t.Fatalf("ListWorkloads after removal failed: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("active len after w2 removal = %d, want 2", len(active))
	}

	gotW2, err := db.GetWorkload(w2.ID)
	if err != nil || gotW2 == nil {
		t.Fatalf("GetWorkload(w2) = (%v, %v)", gotW2, err)
	}
	if gotW2.Active {
		t.Fatalf("expected w2 to be marked inactive after disappearing from scan")
	}
	if gotW2.RemovedAt == nil {
		t.Fatalf("expected w2.RemovedAt to be set")
	}

	// Historical job must still exist
	job, err := db.GetUpdateJob("job-samba-1")
	if err != nil || job == nil {
		t.Fatalf("expected w2 update_job history preserved, got (%v, %v)", job, err)
	}

	// 3. Transient k8s scan failure must NOT deactivate remaining active k8s workloads
	k8sErr = errors.New("k8s apiserver timeout")
	sched.RunCheck(context.Background())
	k8sErr = nil

	gotW1, err := db.GetWorkload(w1.ID)
	if err != nil || gotW1 == nil || !gotW1.Active {
		t.Fatalf("expected w1 to stay active on transient k8s scan failure, got %+v (err=%v)", gotW1, err)
	}

	// 4. w2 reappears in a later scan -> automatically re-enabled & retains LastUpdatedAt
	currentK8s = []*db.Workload{w1, w2}
	sched.RunCheck(context.Background())

	gotW2, err = db.GetWorkload(w2.ID)
	if err != nil || gotW2 == nil {
		t.Fatalf("GetWorkload(w2) after re-enable = (%v, %v)", gotW2, err)
	}
	if !gotW2.Active || gotW2.RemovedAt != nil {
		t.Fatalf("expected w2 to be re-activated with RemovedAt=nil, got %+v", gotW2)
	}
	if gotW2.LastUpdatedAt == nil || !gotW2.LastUpdatedAt.Equal(lastUpdated) {
		t.Fatalf("expected w2.LastUpdatedAt %v to be preserved, got %v", lastUpdated, gotW2.LastUpdatedAt)
	}

	// 5. All k8s workloads removed (empty slice, nil error) -> k8s workloads deactivated, compose untouched
	currentK8s = nil
	sched.RunCheck(context.Background())

	active, err = db.ListWorkloads()
	if err != nil {
		t.Fatalf("ListWorkloads after emptying k8s failed: %v", err)
	}
	if len(active) != 1 || active[0].ID != c1.ID {
		t.Fatalf("expected only compose workload %s active, got %+v", c1.ID, active)
	}
}
