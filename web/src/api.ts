export type AppMode = 'client' | 'server';

export interface InfoResponse {
  mode: AppMode;
  authRequired: boolean;
}

export interface LoginResponse {
  token: string;
  expiresAt: string;
  username: string;
  mode: AppMode;
}

export interface TunnelView {
  id: string;
  localIP: string;
  localPort: number;
  remoteIP: string;
  remotePort: number;
  enabled: boolean;
  status: 'listening' | 'error' | 'disabled' | 'pending' | 'disconnected' | string;
  error?: string;
  activeConns: number;
  txBytes: number;
  rxBytes: number;
}

export interface ClientTLS {
  serverName?: string;
  insecure?: boolean;
}

export interface ClientServerView {
  id: string;
  serverAddr: string;
  hasPsk: boolean;
  tls?: ClientTLS;
  enabled: boolean;
  state: 'connecting' | 'connected' | 'reconnecting' | 'auth_failed' | 'disabled' | string;
  lastError?: string;
  sessionId?: string;
  connectedAt?: string;
  activeConns: number;
  txBytes: number;
  rxBytes: number;
  tunnels: TunnelView[];
}

export interface ClientStatus {
  mode: 'client';
  connectedServers: number;
  totalServers: number;
  activeConns: number;
  txBytes: number;
  rxBytes: number;
  servers: ClientServerView[];
}

export interface ServerTunnelInfo {
  id: string;
  localIP: string;
  localPort: number;
  remoteIP: string;
  remotePort: number;
  listenAddr: string;
  activeConns: number;
  txBytes: number;
  rxBytes: number;
}

export interface SessionInfo {
  id: string;
  remoteAddr: string;
  connectedAt: string;
  rttMs: number;
  activeConns: number;
  txBytes: number;
  rxBytes: number;
  tunnels: ServerTunnelInfo[];
}

export interface ServerStatus {
  mode: 'server';
  listenAddr: string;
  startedAt: string;
  sessions: SessionInfo[];
  activeConns: number;
  txBytes: number;
  rxBytes: number;
  tunnelCount: number;
}

export interface ServerInput {
  server: string;
  psk?: string;
  tls?: ClientTLS;
  enabled?: boolean;
}

export interface TunnelInput {
  localIP: string;
  localPort: number;
  remoteIP: string;
  remotePort: number;
  enabled?: boolean;
}

const TOKEN_KEY = 'frit_jwt_token';

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) || '';
}

export function setToken(token: string): void {
  if (token) {
    localStorage.setItem(TOKEN_KEY, token);
  } else {
    localStorage.removeItem(TOKEN_KEY);
  }
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const token = getToken();
  const headers = new Headers(init?.headers || {});
  if (init?.body && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  if (token) {
    headers.set('Authorization', `Bearer ${token}`);
  }
  const resp = await fetch(path, { ...init, headers });
  const text = await resp.text();
  let data: any = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = null;
  }
  if (!resp.ok) {
    throw new ApiError(resp.status, data?.error || resp.statusText || '请求失败');
  }
  return data as T;
}

export const api = {
  info: () => request<InfoResponse>('/api/info'),
  login: (username: string, password: string) =>
    request<LoginResponse>('/api/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  me: () => request<{ username: string; mode: AppMode; exp: number }>('/api/auth/me'),
  clientStatus: () => request<ClientStatus>('/api/client/status'),
  addServer: (input: ServerInput) =>
    request<ClientServerView>('/api/client/servers', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  updateServer: (serverId: string, input: Partial<ServerInput>) =>
    request<ClientServerView>(`/api/client/servers/${encodeURIComponent(serverId)}`, {
      method: 'PATCH',
      body: JSON.stringify(input),
    }),
  removeServer: (serverId: string) =>
    request<{ ok: boolean; id: string }>(`/api/client/servers/${encodeURIComponent(serverId)}`, {
      method: 'DELETE',
    }),
  addTunnel: (serverId: string, input: TunnelInput) =>
    request<TunnelView>(`/api/client/servers/${encodeURIComponent(serverId)}/tunnels`, {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  updateTunnel: (serverId: string, id: string, input: Partial<TunnelInput>) =>
    request<TunnelView>(
      `/api/client/servers/${encodeURIComponent(serverId)}/tunnels/${encodeURIComponent(id)}`,
      {
        method: 'PATCH',
        body: JSON.stringify(input),
      }
    ),
  removeTunnel: (serverId: string, id: string) =>
    request<{ ok: boolean; id: string }>(
      `/api/client/servers/${encodeURIComponent(serverId)}/tunnels/${encodeURIComponent(id)}`,
      {
        method: 'DELETE',
      }
    ),
  serverStatus: () => request<ServerStatus>('/api/server/status'),
  kickSession: (id: string) =>
    request<{ ok: boolean; id: string }>(`/api/server/sessions/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),
};

export function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let idx = 0;
  let val = bytes;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val < 10 && idx > 0 ? val.toFixed(2) : val < 100 && idx > 0 ? val.toFixed(1) : Math.round(val)} ${units[idx]}`;
}

export function formatDuration(iso?: string): string {
  if (!iso) return '-';
  const diffSec = Math.max(0, Math.floor((Date.now() - new Date(iso).getTime()) / 1000));
  const d = Math.floor(diffSec / 86400);
  const h = Math.floor((diffSec % 86400) / 3600);
  const m = Math.floor((diffSec % 3600) / 60);
  const s = diffSec % 60;
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${s}s`;
  return `${s}s`;
}
