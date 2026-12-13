// every call to the backend lives in this file, so if you change an endpoint
// (or point the ui at a different server) this is the only place to touch.
// paths are relative on purpose: dev goes through the vite proxy, prod is same-origin.

// input ext -> list of output exts, straight from GET /api/formats
export type FormatMap = Record<string, string[]>;

// GET /api/config, mirrors the env vars on the server
export interface AppConfig {
  maxUploadMB: number;
  fileTTLMinutes: number;
}

// same shape as the Job json in internal/jobs/jobs.go
export type JobStatus = "queued" | "running" | "done" | "failed";

export interface Job {
  id: string;
  status: JobStatus;
  progress: number; // 0-100
  filename?: string;
  size?: number;
  error?: string;
}

// the backend always answers errors as {"error": "..."}, this turns that into a thrown Error
async function request<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, init);

  // 204 = nothing to parse (delete)
  if (res.status === 204) return undefined as T;

  // might not be json at all (proxy error page etc), so don't blow up on that
  const data = await res.json().catch(() => null);
  if (!res.ok) throw new Error(data?.error ?? `request failed (${res.status})`);
  return data as T;
}

export const getFormats = () => request<FormatMap>("/api/formats");

export const getConfig = () => request<AppConfig>("/api/config");

export function createJob(file: File, targetFormat: string) {
  const body = new FormData();
  body.append("file", file);
  body.append("targetFormat", targetFormat);
  return request<{ id: string }>("/api/jobs", { method: "POST", body });
}

export const getJob = (id: string) => request<Job>(`/api/jobs/${id}`);

export const deleteJob = (id: string) =>
  request<void>(`/api/jobs/${id}`, { method: "DELETE" });

// not a fetch, it's just the url the "save file" button points to
export const downloadUrl = (id: string) => `/api/jobs/${id}/download`;
