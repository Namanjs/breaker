import type { DryRunReport, EnvironmentSummary, PolicyOp } from "./types";

const apiBase = (import.meta.env.VITE_API_BASE_URL ?? "").trim().replace(/\/+$/, "");

export function apiUrl(path: string): string {
  return apiBase ? `${apiBase}${path}` : path;
}

export interface DraftResult {
  proposal: { summary: string; rationale: string; ops: PolicyOp[] };
  dry_run: DryRunReport;
  environment: EnvironmentSummary;
}

export function apiClient(token: string) {
  return async function request<T>(path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
    const response = await fetch(apiUrl(path), {
      method: body === undefined ? "GET" : "POST",
      headers: { ...(body === undefined ? {} : { "Content-Type": "application/json" }), ...(token ? { Authorization: `Bearer ${token}` } : {}) },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal,
    });
    const value = await response.json();
    if (!response.ok) throw new Error(value.error || `Request failed (${response.status})`);
    return value as T;
  };
}
