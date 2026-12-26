package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"container-updater/backend/internal/db"

	"github.com/go-chi/chi/v5"
)

func strPtr(s string) *string {
	return &s
}

func setupAPITestDB(t *testing.T) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "api.sqlite")
	if err := db.Init(dbPath); err != nil {
		t.Fatalf("db.Init failed: %v", err)
	}
	t.Cleanup(func() {
		db.DB.Close()
	})
}

func TestHandleListWorkloads_ExcludesInactiveByDefault(t *testing.T) {
	setupAPITestDB(t)

	now := time.Now().UTC().Truncate(time.Second)
	removedAt := now.Add(-time.Hour)

	activeWorkload := &db.Workload{
		ID:               "k8s:default:deploy:active-app:app",
		Name:             "active-app",
		NamespaceProject: "default",
		OrchestratorType: "kubernetes",
		CurrentImage:     "nginx:1.27.0",
		CurrentDigest:    "aaa",
		UpdateStatus:     "up_to_date",
		Active:           true,
		LastCheckedAt:    &now,
	}
	inactiveWorkload := &db.Workload{
		ID:               "k8s:default:deploy:wireguard:wireguard",
		Name:             "wireguard",
		NamespaceProject: "default",
		OrchestratorType: "kubernetes",
		CurrentImage:     "lscr.io/linuxserver/wireguard:latest",
		CurrentDigest:    "bbb",
		UpdateStatus:     "failed",
		Active:           false,
		RemovedAt:        &removedAt,
		LastCheckedAt:    &now,
	}

	if err := db.SaveWorkload(activeWorkload); err != nil {
		t.Fatalf("SaveWorkload active failed: %v", err)
	}
	if err := db.SaveWorkload(inactiveWorkload); err != nil {
		t.Fatalf("SaveWorkload inactive failed: %v", err)
	}

	// Default listing: only active workloads
	req := httptest.NewRequest(http.MethodGet, "/api/workloads", nil)
	rec := httptest.NewRecorder()
	HandleListWorkloads(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/workloads status = %d, want 200", rec.Code)
	}
	var defaultList []db.Workload
	if err := json.NewDecoder(rec.Body).Decode(&defaultList); err != nil {
		t.Fatalf("decode default workloads: %v", err)
	}
	if len(defaultList) != 1 || defaultList[0].ID != activeWorkload.ID {
		t.Fatalf("default list = %+v, want only %s", defaultList, activeWorkload.ID)
	}

	// include_inactive=true: returns both active and archived workloads
	reqAll := httptest.NewRequest(http.MethodGet, "/api/workloads?include_inactive=true", nil)
	recAll := httptest.NewRecorder()
	HandleListWorkloads(recAll, reqAll)

	if recAll.Code != http.StatusOK {
		t.Fatalf("GET /api/workloads?include_inactive=true status = %d, want 200", recAll.Code)
	}
	var allList []db.Workload
	if err := json.NewDecoder(recAll.Body).Decode(&allList); err != nil {
		t.Fatalf("decode all workloads: %v", err)
	}
	if len(allList) != 2 {
		t.Fatalf("include_inactive list len = %d, want 2", len(allList))
	}
}

func TestHandleTriggerUpdate_RejectsInactiveWorkload(t *testing.T) {
	setupAPITestDB(t)

	now := time.Now().UTC().Truncate(time.Second)
	removedAt := now.Add(-10 * time.Minute)

	disabledWorkload := &db.Workload{
		ID:               "k8s:timemachine:deploy:timemachine-samba:samba",
		Name:             "timemachine-samba",
		NamespaceProject: "timemachine",
		OrchestratorType: "kubernetes",
		CurrentImage:     "dperson/samba:1.0.0",
		CurrentDigest:    "sha256:111",
		NewImage:         strPtr("dperson/samba:1.1.0"),
		NewDigest:        strPtr("sha256:222"),
		UpdateStatus:     "update_available",
		Active:           false,
		RemovedAt:        &removedAt,
		LastCheckedAt:    &now,
	}
	if err := db.SaveWorkload(disabledWorkload); err != nil {
		t.Fatalf("SaveWorkload disabled failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/workloads/"+disabledWorkload.ID+"/update", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", disabledWorkload.ID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rec := httptest.NewRecorder()
	HandleTriggerUpdate(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /api/workloads/{id}/update for inactive workload status = %d, want %d (body=%q)",
			rec.Code, http.StatusConflict, rec.Body.String())
	}

	// Ensure no update_job was created for the rejected workload
	var count int
	if err := db.DB.QueryRow(`SELECT COUNT(*) FROM update_jobs WHERE workload_id = ?`, disabledWorkload.ID).Scan(&count); err != nil {
		t.Fatalf("query update_jobs count failed: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 update_jobs created for inactive workload, got %d", count)
	}
}

func TestHandleGetStatsAndAuditLogs_InactiveWorkloads(t *testing.T) {
	setupAPITestDB(t)

	now := time.Now().UTC().Truncate(time.Second)
	removedAt := now.Add(-time.Hour)

	activeWorkload := &db.Workload{
		ID:               "k8s:default:deploy:web:web",
		Name:             "web",
		NamespaceProject: "default",
		OrchestratorType: "kubernetes",
		CurrentImage:     "nginx:1.27.0",
		CurrentDigest:    "aaa",
		NewImage:         strPtr("nginx:1.27.1"),
		NewDigest:        strPtr("bbb"),
		UpdateStatus:     "update_available",
		Active:           true,
		LastCheckedAt:    &now,
	}
	inactiveWorkload := &db.Workload{
		ID:               "k8s:default:deploy:old:old",
		Name:             "old",
		NamespaceProject: "default",
		OrchestratorType: "kubernetes",
		CurrentImage:     "busybox:1.35",
		CurrentDigest:    "ccc",
		NewImage:         strPtr("busybox:1.36"),
		NewDigest:        strPtr("ddd"),
		UpdateStatus:     "update_available",
		Active:           false,
		RemovedAt:        &removedAt,
		LastCheckedAt:    &now,
	}

	if err := db.SaveWorkload(activeWorkload); err != nil {
		t.Fatalf("SaveWorkload active failed: %v", err)
	}
	if err := db.SaveWorkload(inactiveWorkload); err != nil {
		t.Fatalf("SaveWorkload inactive failed: %v", err)
	}
	if err := db.SaveUpdateJob(&db.UpdateJob{
		ID:         "job-old-1",
		WorkloadID: inactiveWorkload.ID,
		Status:     "completed",
		CreatedAt:  now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("SaveUpdateJob failed: %v", err)
	}

	// Stats should only count active workloads, while preserving completed update job count
	statsReq := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	statsRec := httptest.NewRecorder()
	HandleGetStats(statsRec, statsReq)

	if statsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/stats status = %d, want 200", statsRec.Code)
	}
	var stats AppStats
	if err := json.NewDecoder(statsRec.Body).Decode(&stats); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	if stats.TotalWorkloads != 1 || stats.UpdatesAvailable != 1 || stats.SuccessfulUpdates != 1 {
		t.Fatalf("unexpected stats: %+v, want Total=1, UpdatesAvailable=1, SuccessfulUpdates=1", stats)
	}

	// Audit logs must preserve history for inactive workloads and indicate workload_active=false
	logsReq := httptest.NewRequest(http.MethodGet, "/api/audit-logs", nil)
	logsRec := httptest.NewRecorder()
	HandleListAuditLogs(logsRec, logsReq)

	if logsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/audit-logs status = %d, want 200", logsRec.Code)
	}
	var logs []AuditLogItem
	if err := json.NewDecoder(logsRec.Body).Decode(&logs); err != nil {
		t.Fatalf("decode audit logs: %v", err)
	}
	if len(logs) != 1 || logs[0].WorkloadID != inactiveWorkload.ID || logs[0].WorkloadActive {
		t.Fatalf("unexpected audit logs: %+v", logs)
	}
}
