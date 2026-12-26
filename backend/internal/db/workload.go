package db

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

type Workload struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	NamespaceProject string     `json:"namespace_project"`
	OrchestratorType string     `json:"orchestrator_type"` // "compose" or "kubernetes"
	CurrentImage     string     `json:"current_image"`
	CurrentDigest    string     `json:"current_digest"`
	NewImage         *string    `json:"new_image,omitempty"`
	NewDigest        *string    `json:"new_digest,omitempty"`
	TrackTag         *string    `json:"track_tag,omitempty"`
	UpdateStatus     string     `json:"update_status"` // 'up_to_date', 'update_available', 'updating', 'failed'
	Active           bool       `json:"active"`
	RemovedAt        *time.Time `json:"removed_at,omitempty"`
	LastCheckedAt    *time.Time `json:"last_checked_at,omitempty"`
	LastUpdatedAt    *time.Time `json:"last_updated_at,omitempty"`
}

func SaveWorkload(w *Workload) error {
	query := `
		INSERT INTO workloads (
			id, name, namespace_project, orchestrator_type, current_image, current_digest,
			new_image, new_digest, track_tag, update_status, active, removed_at, last_checked_at, last_updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name,
			namespace_project=excluded.namespace_project,
			orchestrator_type=excluded.orchestrator_type,
			current_image=excluded.current_image,
			current_digest=excluded.current_digest,
			new_image=excluded.new_image,
			new_digest=excluded.new_digest,
			track_tag=excluded.track_tag,
			update_status=excluded.update_status,
			active=excluded.active,
			removed_at=excluded.removed_at,
			last_checked_at=excluded.last_checked_at,
			last_updated_at=excluded.last_updated_at;
	`
	_, err := DB.Exec(
		query,
		w.ID, w.Name, w.NamespaceProject, w.OrchestratorType, w.CurrentImage, w.CurrentDigest,
		w.NewImage, w.NewDigest, w.TrackTag, w.UpdateStatus, w.Active, w.RemovedAt, w.LastCheckedAt, w.LastUpdatedAt,
	)
	return err
}

const workloadSelectCols = `id, name, namespace_project, orchestrator_type, current_image, current_digest,
		       new_image, new_digest, track_tag, update_status, active, removed_at, last_checked_at, last_updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanWorkload(scanner rowScanner) (*Workload, error) {
	w := &Workload{}
	var removedAtVal, lastCheckedVal, lastUpdatedVal interface{}
	err := scanner.Scan(
		&w.ID, &w.Name, &w.NamespaceProject, &w.OrchestratorType, &w.CurrentImage, &w.CurrentDigest,
		&w.NewImage, &w.NewDigest, &w.TrackTag, &w.UpdateStatus, &w.Active, &removedAtVal, &lastCheckedVal, &lastUpdatedVal,
	)
	if err != nil {
		return nil, err
	}

	if t, err := ParseTime(removedAtVal); err == nil && !t.IsZero() {
		w.RemovedAt = &t
	}
	if t, err := ParseTime(lastCheckedVal); err == nil && !t.IsZero() {
		w.LastCheckedAt = &t
	}
	if t, err := ParseTime(lastUpdatedVal); err == nil && !t.IsZero() {
		w.LastUpdatedAt = &t
	}
	return w, nil
}

func GetWorkload(id string) (*Workload, error) {
	query := `SELECT ` + workloadSelectCols + ` FROM workloads WHERE id = ?`
	w, err := scanWorkload(DB.QueryRow(query, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return w, nil
}

func ListWorkloads() ([]*Workload, error) {
	return ListWorkloadsWithOptions(false)
}

func ListWorkloadsWithOptions(includeInactive bool) ([]*Workload, error) {
	query := `SELECT ` + workloadSelectCols + ` FROM workloads`
	if !includeInactive {
		query += ` WHERE active = 1`
	}
	rows, err := DB.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []*Workload
	for rows.Next() {
		w, err := scanWorkload(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return list, nil
}

// DeactivateMissingWorkloads soft-hides any currently active workload belonging to orchestratorType
// whose ID was not discovered in the latest scan, preserving workload records and update_jobs history.
func DeactivateMissingWorkloads(orchestratorType string, activeIDs []string, removedAt time.Time) (int64, error) {
	args := make([]any, 0, 2+len(activeIDs))
	args = append(args, removedAt, orchestratorType)

	query := `UPDATE workloads SET active = 0, removed_at = ? WHERE orchestrator_type = ? AND active = 1`
	if len(activeIDs) > 0 {
		placeholders := make([]string, len(activeIDs))
		for i, id := range activeIDs {
			placeholders[i] = "?"
			args = append(args, id)
		}
		query += ` AND id NOT IN (` + strings.Join(placeholders, ",") + `)`
	}

	res, err := DB.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func UpdateWorkloadStatus(id string, status string) error {
	query := `UPDATE workloads SET update_status = ?, last_updated_at = ? WHERE id = ?`
	_, err := DB.Exec(query, status, time.Now(), id)
	return err
}

func DeleteWorkload(id string) error {
	query := `DELETE FROM workloads WHERE id = ?`
	_, err := DB.Exec(query, id)
	return err
}
