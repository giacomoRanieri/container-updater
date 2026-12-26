package monitor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"container-updater/backend/internal/config"
	"container-updater/backend/internal/db"
	"container-updater/backend/internal/docker"
	"container-updater/backend/internal/k8s"
	"container-updater/backend/internal/logger"
	"container-updater/backend/internal/notify"

	"github.com/robfig/cron/v3"
)

var GlobalScheduler *MonitorScheduler

type MonitorScheduler struct {
	cron                *cron.Cron
	dockerClient        *docker.DockerClient
	k8sClient           *k8s.K8sClient
	listDockerWorkloads func(ctx context.Context) ([]*db.Workload, error)
	listK8sWorkloads    func(ctx context.Context) ([]*db.Workload, error)
	checkWorkload       func(ctx context.Context, w *db.Workload) (bool, error)
}

func NewMonitorScheduler() (*MonitorScheduler, error) {
	dClient, err := docker.NewDockerClient()
	if err != nil {
		logger.Log.Warn("Docker client initialization skipped or failed (is Docker running?)", "error", err)
	}

	kClient, err := k8s.NewK8sClient()
	if err != nil {
		logger.Log.Warn("Kubernetes client initialization skipped or failed", "error", err)
	}

	s := &MonitorScheduler{
		cron:         cron.New(),
		dockerClient: dClient,
		k8sClient:    kClient,
	}
	GlobalScheduler = s
	return s, nil
}

func (s *MonitorScheduler) Start(ctx context.Context) error {
	schedule := config.GlobalConfig.CronSchedule
	logger.Log.Info("Starting monitor scheduler", "schedule", schedule)

	_, err := s.cron.AddFunc(schedule, func() {
		s.RunCheck(ctx)
	})
	if err != nil {
		return fmt.Errorf("failed to schedule cron function: %w", err)
	}

	s.cron.Start()
	return nil
}

func (s *MonitorScheduler) Stop() {
	if s.cron != nil {
		s.cron.Stop()
	}
	if s.dockerClient != nil {
		s.dockerClient.Close()
	}
}

// RunCheck executes a full scan of Docker and Kubernetes workloads and reconciles
// previously stored workloads that are no longer discovered as inactive (soft-hide).
func (s *MonitorScheduler) RunCheck(ctx context.Context) {
	logger.Log.Info("Scheduled workload check sequence started...")

	var detectedWorkloads []*db.Workload
	var dockerScanned, k8sScanned bool
	var dockerActiveIDs, k8sActiveIDs []string

	// 1. Scan Docker containers
	if s.listDockerWorkloads != nil || s.dockerClient != nil {
		listFn := s.listDockerWorkloads
		if listFn == nil {
			listFn = s.dockerClient.ListMonitoredContainers
		}
		dockerWorkloads, err := listFn(ctx)
		if err == nil {
			dockerScanned = true
			for _, w := range dockerWorkloads {
				dockerActiveIDs = append(dockerActiveIDs, w.ID)
			}
			detectedWorkloads = append(detectedWorkloads, dockerWorkloads...)
		} else {
			logger.Log.Error("Docker scan failed", "error", err)
		}
	}

	// 2. Scan Kubernetes workloads
	if s.listK8sWorkloads != nil || s.k8sClient != nil {
		listFn := s.listK8sWorkloads
		if listFn == nil {
			listFn = s.k8sClient.ListMonitoredWorkloads
		}
		k8sWorkloads, err := listFn(ctx)
		if err == nil {
			k8sScanned = true
			for _, w := range k8sWorkloads {
				k8sActiveIDs = append(k8sActiveIDs, w.ID)
			}
			detectedWorkloads = append(detectedWorkloads, k8sWorkloads...)
		} else {
			logger.Log.Error("Kubernetes scan failed", "error", err)
		}
	}

	checkFn := s.checkWorkload
	if checkFn == nil {
		checkFn = func(ctx context.Context, w *db.Workload) (bool, error) {
			return CheckWorkloadUpdate(ctx, s.dockerClient, w)
		}
	}

	// 3. Process each discovered workload (and auto-reactivate if previously hidden)
	for _, w := range detectedWorkloads {
		// Read existing state from database if present
		existing, err := db.GetWorkload(w.ID)
		if err != nil {
			logger.Log.Error("failed to fetch workload from DB", "id", w.ID, "error", err)
			continue
		}

		w.Active = true
		w.RemovedAt = nil

		if existing != nil {
			// Retain fields like last updated
			w.LastUpdatedAt = existing.LastUpdatedAt
			if !existing.Active {
				logger.Log.Info("Re-activated previously inactive workload", "id", w.ID, "name", w.Name)
			}
		}

		// Run comparison check against registry
		isNewUpdate, err := checkFn(ctx, w)
		if err != nil {
			logger.Log.Error("registry check failed for workload", "name", w.Name, "error", err)
			w.UpdateStatus = "failed"
		} else if isNewUpdate {
			// Notify if update newly detected or target image changed
			if existing == nil || !existing.Active || existing.UpdateStatus != "update_available" || !stringPtrEqual(existing.NewImage, w.NewImage) {
				logger.Log.Info("new update detected, preparing notification...", "workload", w.Name)
				s.notifyUpdate(ctx, w)
			}
		}

		// Save/persist to DB
		if err := db.SaveWorkload(w); err != nil {
			logger.Log.Error("failed to save workload details to DB", "id", w.ID, "error", err)
		}
	}

	// 4. Reconcile missing workloads per successfully scanned orchestrator (soft-hide)
	reconciledAt := time.Now()
	if dockerScanned {
		deactivated, err := db.DeactivateMissingWorkloads("compose", dockerActiveIDs, reconciledAt)
		if err != nil {
			logger.Log.Error("failed to deactivate missing Docker workloads", "error", err)
		} else if deactivated > 0 {
			logger.Log.Info("Deactivated missing Docker workloads", "count", deactivated)
		}
	}
	if k8sScanned {
		deactivated, err := db.DeactivateMissingWorkloads("kubernetes", k8sActiveIDs, reconciledAt)
		if err != nil {
			logger.Log.Error("failed to deactivate missing Kubernetes workloads", "error", err)
		} else if deactivated > 0 {
			logger.Log.Info("Deactivated missing Kubernetes workloads", "count", deactivated)
		}
	}

	logger.Log.Info("Scheduled workload check sequence completed.")
}

func stringPtrEqual(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func (s *MonitorScheduler) notifyUpdate(ctx context.Context, w *db.Workload) {
	title := fmt.Sprintf("Update Available for %s", w.Name)

	newDigest := ""
	if w.NewDigest != nil {
		newDigest = *w.NewDigest
	}

	var extraLines strings.Builder
	if w.NewImage != nil && *w.NewImage != "" {
		fmt.Fprintf(&extraLines, "* **New Image**: %s\n", *w.NewImage)
	}
	if w.TrackTag != nil && *w.TrackTag != "" {
		fmt.Fprintf(&extraLines, "* **Tracked Channel**: %s\n", *w.TrackTag)
	}

	body := fmt.Sprintf(`### Container Update Detected 🚀

* **Workload Name**: %s
* **Orchestrator**: %s
* **Namespace/Project**: %s
* **Current Image**: %s
%s* **Current Digest**: %s
* **New Digest**: %s
`, w.Name, w.OrchestratorType, w.NamespaceProject, w.CurrentImage, extraLines.String(), w.CurrentDigest, newDigest)

	// Fetch changelog if image has a linked GitHub source in container image inspect labels
	// We check for Docker containers
	if w.OrchestratorType == "compose" && s.dockerClient != nil {
		// Retrieve container ID (extracted from db.Workload.ID "docker-{container_id}")
		containerID := strings.TrimPrefix(w.ID, "docker-")
		inspect, err := s.dockerClient.API().ContainerInspect(ctx, containerID)
		if err == nil {
			imgInspect, _, err := s.dockerClient.API().ImageInspectWithRaw(ctx, inspect.Image)
			if err == nil {
				githubURL := notify.ExtractGithubSource(imgInspect.Config.Labels)
				if githubURL != "" {
					logger.Log.Info("fetching release notes...", "url", githubURL)
					changelog, err := notify.FetchLatestReleaseNotes(ctx, githubURL)
					if err == nil {
						body = body + "\n---\n\n" + changelog
					} else {
						logger.Log.Warn("failed to fetch release notes from GitHub", "url", githubURL, "error", err)
					}
				}
			}
		}
	}

	// Dispatch notification via Apprise
	if err := notify.SendNotification(ctx, title, body); err != nil {
		logger.Log.Error("notification delivery failed", "error", err)
	}
}
