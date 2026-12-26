import { getBackendUrl, getWebSocketUrl } from "./config";

export interface Workload {
  id: string;
  name: string;
  namespace_project: string;
  orchestrator_type: "compose" | "kubernetes";
  current_image: string;
  current_digest: string;
  new_image?: string;
  new_digest?: string;
  track_tag?: string;
  update_status: "up_to_date" | "update_available" | "updating" | "failed";
  active: boolean;
  removed_at?: string;
  last_checked_at?: string;
  last_updated_at?: string;
}

export interface AuditLogItem {
  id: string;
  workload_id: string;
  workload_name: string;
  workload_active?: boolean;
  status: "pending" | "in_progress" | "completed" | "failed" | "rolled_back";
  error_message?: string;
  created_at: string;
  updated_at: string;
}

export interface AppStats {
  total_workloads: number;
  updates_available: number;
  successful_updates: number;
  last_check_at?: string;
}

export interface NotificationService {
  id: string;
  name: string;
  apprise_url: string;
  is_enabled: boolean;
  created_at?: string;
}

export interface RegistryCredential {
  id: string;
  server_address: string;
  username: string;
  password: string;
  created_at?: string;
}

export interface WebSocketEventData {
  id?: string;
  update_status?: Workload["update_status"];
  workload_id?: string;
  percent_complete?: number;
  message?: string;
  status?: string;
  [key: string]: unknown;
}

// Fetch helper with standard headers and credentials
async function apiRequest<T>(path: string, options: RequestInit = {}): Promise<T> {
  const backendUrl = getBackendUrl();
  const url = `${backendUrl}${path}`;
  const response = await fetch(url, {
    ...options,
    headers: {
      "Accept": "application/json",
      "Content-Type": "application/json",
      ...options.headers,
    },
    credentials: "include",
  });

  if (!response.ok) {
    if (response.status === 401) {
      // Prompt OIDC redirect
      if (typeof window !== "undefined") {
        window.location.href = `${backendUrl}/api/auth/login`;
      }
    }
    throw new Error(`API error ${response.status}: ${response.statusText}`);
  }

  if (response.status === 204) {
    return {} as T;
  }

  return response.json();
}

export async function fetchWorkloads(includeInactive = false): Promise<Workload[]> {
  const query = includeInactive ? "?include_inactive=true" : "";
  return apiRequest<Workload[]>(`/api/workloads${query}`);
}

export async function fetchAuditLogs(): Promise<AuditLogItem[]> {
  return apiRequest<AuditLogItem[]>("/api/audit-logs");
}

export async function fetchStats(): Promise<AppStats> {
  return apiRequest<AppStats>("/api/stats");
}

export async function fetchNotifications(): Promise<NotificationService[]> {
  return apiRequest<NotificationService[]>("/api/notifications");
}

export async function fetchRegistries(): Promise<RegistryCredential[]> {
  return apiRequest<RegistryCredential[]>("/api/registries");
}

export async function saveRegistry(credential: Omit<RegistryCredential, "id"> & { id?: string }): Promise<RegistryCredential> {
  return apiRequest<RegistryCredential>("/api/registries", {
    method: "POST",
    body: JSON.stringify(credential),
  });
}

export async function deleteRegistry(id: string): Promise<void> {
  return apiRequest<void>(`/api/registries/${id}`, {
    method: "DELETE",
  });
}

export async function saveNotification(service: Omit<NotificationService, "id"> & { id?: string }): Promise<NotificationService> {
  return apiRequest<NotificationService>("/api/notifications", {
    method: "POST",
    body: JSON.stringify(service),
  });
}

export async function triggerWorkloadUpdate(id: string): Promise<{ job_id: string; status: string; message: string }> {
  return apiRequest<{ job_id: string; status: string; message: string }>(`/api/workloads/${id}/update`, {
    method: "POST",
  });
}

export async function triggerManualScan(): Promise<{ status: string; message: string }> {
  return apiRequest<{ status: string; message: string }>("/api/scan", {
    method: "POST",
  });
}

// WebSocket real-time subscription
export function connectWebSocket(
  onEvent: (event: string, data: WebSocketEventData) => void,
  onClose?: () => void
): () => void {
  let ws: WebSocket | null = null;
  let reconnectTimer: NodeJS.Timeout | null = null;
  let isClosed = false;

  function connect() {
    if (isClosed) return;

    const wsUrl = getWebSocketUrl();
    logger("Attempting WebSocket connection to " + wsUrl);
    ws = new WebSocket(wsUrl);

    ws.onmessage = (event) => {
      try {
        const payload = JSON.parse(event.data);
        if (payload && payload.event) {
          onEvent(payload.event, payload.data);
        }
      } catch (err) {
        console.error("Failed to parse WebSocket message:", err);
      }
    };

    ws.onclose = () => {
      logger("WebSocket connection closed.");
      if (onClose) onClose();
      // Retry connection after 5 seconds if not explicitly closed by client
      if (!isClosed) {
        reconnectTimer = setTimeout(connect, 5000);
      }
    };

    ws.onerror = (err) => {
      console.error("WebSocket connection error:", err);
    };
  }

  connect();

  // Return un-subscribe cleanup function
  return () => {
    isClosed = true;
    if (reconnectTimer) clearTimeout(reconnectTimer);
    if (ws) ws.close();
  };
}

function logger(msg: string) {
  if (process.env.NODE_ENV !== "production") {
    console.log(`[WebSocket] ${msg}`);
  }
}
