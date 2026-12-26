import { FormEvent, useEffect, useState } from 'react';
import {
  Activity,
  ArrowRight,
  LogOut,
  Network,
  Pencil,
  Plus,
  Power,
  Server as ServerIcon,
  ShieldCheck,
  Trash2,
  Unplug,
  Wifi,
} from 'lucide-react';
import {
  api,
  ApiError,
  AppMode,
  ClientStatus,
  formatBytes,
  formatDuration,
  getToken,
  ServerStatus,
  setToken,
  TunnelInput,
  TunnelView,
} from './api';

export default function App() {
  const [mode, setMode] = useState<AppMode | null>(null);
  const [username, setUsername] = useState<string>('');
  const [authed, setAuthed] = useState(false);
  const [bootErr, setBootErr] = useState('');

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const info = await api.info();
        if (cancelled) return;
        setMode(info.mode);
        if (getToken()) {
          try {
            const me = await api.me();
            if (!cancelled && me.mode === info.mode) {
              setUsername(me.username);
              setAuthed(true);
            }
          } catch {
            setToken('');
          }
        }
      } catch (e: any) {
        if (!cancelled) setBootErr(e?.message || '无法连接后端服务');
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  const handleLogout = () => {
    setToken('');
    setAuthed(false);
    setUsername('');
  };

  if (bootErr) {
    return (
      <div className="login-wrap">
        <div className="login-card">
          <div className="alert-err">{bootErr}</div>
          <button className="btn btn-primary" style={{ width: '100%' }} onClick={() => location.reload()}>
            重试
          </button>
        </div>
      </div>
    );
  }

  if (!mode) {
    return (
      <div className="login-wrap">
        <div style={{ color: 'var(--muted)' }}>加载中...</div>
      </div>
    );
  }

  if (!authed) {
    return (
      <LoginView
        mode={mode}
        onSuccess={(user) => {
          setUsername(user);
          setAuthed(true);
        }}
      />
    );
  }

  return mode === 'client' ? (
    <ClientDashboard username={username} onLogout={handleLogout} />
  ) : (
    <ServerDashboard username={username} onLogout={handleLogout} />
  );
}

function LoginView({ mode, onSuccess }: { mode: AppMode; onSuccess: (user: string) => void }) {
  const [username, setUsername] = useState('admin');
  const [password, setPassword] = useState('');
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError('');
    setLoading(true);
    try {
      const res = await api.login(username.trim(), password);
      setToken(res.token);
      onSuccess(res.username);
    } catch (err: any) {
      setError(err?.message || '登录失败');
    } finally {
      setLoading(false);
    }
  };

  return (
    <div className="login-wrap">
      <form className="login-card" onSubmit={submit}>
        <div className="login-header">
          <div className="brand">
            <div className="brand-icon">
              <Network size={18} />
            </div>
            <span>frit</span>
          </div>
          <span className="mode-pill">{mode === 'server' ? 'Server' : 'Client'}</span>
        </div>

        {error && <div className="alert-err">{error}</div>}

        <div className="field">
          <label>账号</label>
          <input
            className="input"
            value={username}
            onChange={(e) => setUsername(e.target.value)}
            autoComplete="username"
            required
          />
        </div>

        <div className="field">
          <label>密码</label>
          <input
            className="input"
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            autoComplete="current-password"
            required
          />
        </div>

        <button className="btn btn-primary" style={{ width: '100%', marginTop: 8 }} disabled={loading}>
          <ShieldCheck size={16} />
          {loading ? '登录中...' : '登录控制台'}
        </button>
      </form>
    </div>
  );
}

function useLiveStatus<T>(
  initialFetch: () => Promise<T>,
  onUnauthorized: () => void
): [T | null, string, () => Promise<void>] {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState('');

  const refresh = async () => {
    try {
      const res = await initialFetch();
      setData(res);
      setError('');
    } catch (e: any) {
      if (e instanceof ApiError && e.status === 401) {
        onUnauthorized();
        return;
      }
      setError(e?.message || '加载失败');
    }
  };

  useEffect(() => {
    refresh();
    const token = getToken();
    const es = new EventSource(`/api/events?token=${encodeURIComponent(token)}`);
    es.addEventListener('status', (ev) => {
      try {
        setData(JSON.parse((ev as MessageEvent).data));
        setError('');
      } catch {
        // ignore malformed event
      }
    });
    es.onerror = () => {
      // Browser EventSource automatically reconnects.
    };
    return () => es.close();
  }, []);

  return [data, error, refresh];
}

function ClientDashboard({ username, onLogout }: { username: string; onLogout: () => void }) {
  const [status, err, refresh] = useLiveStatus<ClientStatus>(() => api.clientStatus(), onLogout);
  const [modalOpen, setModalOpen] = useState(false);
  const [editing, setEditing] = useState<TunnelView | null>(null);
  const [busyId, setBusyId] = useState<string>('');
  const [actionErr, setActionErr] = useState('');

  const stateBadge = (state?: string) => {
    switch (state) {
      case 'connected':
        return <span className="badge badge-green"><span className="badge-dot" />已连接</span>;
      case 'auth_failed':
        return <span className="badge badge-red"><span className="badge-dot" />PSK 鉴权失败</span>;
      case 'reconnecting':
        return <span className="badge badge-amber"><span className="badge-dot" />重连中</span>;
      default:
        return <span className="badge badge-gray"><span className="badge-dot" />连接中</span>;
    }
  };

  const tunnelBadge = (t: TunnelView) => {
    switch (t.status) {
      case 'listening':
        return <span className="badge badge-green"><span className="badge-dot" />监听中</span>;
      case 'error':
        return <span className="badge badge-red"><span className="badge-dot" />绑定失败</span>;
      case 'disabled':
        return <span className="badge badge-gray"><span className="badge-dot" />已停用</span>;
      case 'pending':
        return <span className="badge badge-amber"><span className="badge-dot" />同步中</span>;
      default:
        return <span className="badge badge-amber"><span className="badge-dot" />等待连接</span>;
    }
  };

  const handleToggle = async (t: TunnelView) => {
    setBusyId(t.id);
    setActionErr('');
    try {
      await api.updateTunnel(t.id, { enabled: !t.enabled });
      await refresh();
    } catch (e: any) {
      if (e instanceof ApiError && e.status === 401) onLogout();
      else setActionErr(e?.message || '操作失败');
    } finally {
      setBusyId('');
    }
  };

  const handleDelete = async (t: TunnelView) => {
    if (!confirm(`确定删除转发 ${t.localIP}:${t.localPort} -> ${t.remoteIP}:${t.remotePort} 吗？`)) return;
    setBusyId(t.id);
    setActionErr('');
    try {
      await api.removeTunnel(t.id);
      await refresh();
    } catch (e: any) {
      if (e instanceof ApiError && e.status === 401) onLogout();
      else setActionErr(e?.message || '删除失败');
    } finally {
      setBusyId('');
    }
  };

  const listeningCount = status?.tunnels.filter((t) => t.status === 'listening').length ?? 0;

  return (
    <div className="app-shell">
      <div className="topbar">
        <div className="topbar-left">
          <div className="brand">
            <div className="brand-icon"><Network size={18} /></div>
            <span>frit</span>
          </div>
          <span className="mode-pill">Client</span>
          {stateBadge(status?.state)}
          {status?.sessionId && <span className="mono" style={{ fontSize: 12.5, color: 'var(--muted)' }}>{status.sessionId}</span>}
        </div>
        <div className="topbar-right">
          <span style={{ fontSize: 13, color: 'var(--muted)' }}>{username}</span>
          <button className="btn btn-ghost btn-sm" onClick={onLogout}>
            <LogOut size={14} /> 退出
          </button>
        </div>
      </div>

      {(err || actionErr || status?.lastError) && (
        <div className="alert-err">{actionErr || err || status?.lastError}</div>
      )}

      <div className="kpi-grid">
        <div className="kpi-card">
          <div className="kpi-label"><Wifi size={14} /> 服务端</div>
          <div className="kpi-value mono" style={{ fontSize: 15 }}>{status?.serverAddr || '-'}</div>
          <div className="kpi-sub">
            {status?.connectedAt ? `已在线 ${formatDuration(status.connectedAt)}` : '未建立会话'}
          </div>
        </div>
        <div className="kpi-card">
          <div className="kpi-label"><ServerIcon size={14} /> 转发规则</div>
          <div className="kpi-value">{listeningCount} / {status?.tunnels.length ?? 0}</div>
          <div className="kpi-sub">监听中 / 总规则数</div>
        </div>
        <div className="kpi-card">
          <div className="kpi-label"><Activity size={14} /> 活跃连接</div>
          <div className="kpi-value">{status?.activeConns ?? 0}</div>
          <div className="kpi-sub">当前正在转发的 TCP 连接</div>
        </div>
        <div className="kpi-card">
          <div className="kpi-label">累计流量</div>
          <div className="kpi-value" style={{ fontSize: 16 }}>
            ↑ {formatBytes(status?.txBytes ?? 0)} / ↓ {formatBytes(status?.rxBytes ?? 0)}
          </div>
          <div className="kpi-sub">本地发出 / 远端进入</div>
        </div>
      </div>

      <div className="panel">
        <div className="panel-head">
          <div className="panel-title">动态转发规则</div>
          <button
            className="btn btn-primary btn-sm"
            onClick={() => {
              setEditing(null);
              setModalOpen(true);
            }}
          >
            <Plus size={15} /> 添加转发
          </button>
        </div>

        {!status || status.tunnels.length === 0 ? (
          <div className="empty-state">暂无转发规则，点击右上角「添加转发」即时生效。</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>ID</th>
                  <th>映射方向（本地 → 远端）</th>
                  <th>状态</th>
                  <th>活跃连接</th>
                  <th>流量 (↑ / ↓)</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {status.tunnels.map((t) => (
                  <tr key={t.id}>
                    <td className="mono" style={{ color: 'var(--muted)', fontSize: 12.5 }}>{t.id}</td>
                    <td className="mono">
                      <span>{t.localIP}:{t.localPort}</span>
                      <span className="arrow-chip"><ArrowRight size={13} style={{ verticalAlign: -2 }} /></span>
                      <span style={{ color: '#93b4ff' }}>{t.remoteIP}:{t.remotePort}</span>
                    </td>
                    <td>
                      {tunnelBadge(t)}
                      {t.error && <div className="err-hint">{t.error}</div>}
                    </td>
                    <td>{t.activeConns}</td>
                    <td className="mono" style={{ fontSize: 12.5 }}>
                      ↑ {formatBytes(t.txBytes)} / ↓ {formatBytes(t.rxBytes)}
                    </td>
                    <td>
                      <div className="actions">
                        <button
                          className="btn btn-ghost btn-sm"
                          disabled={busyId === t.id}
                          onClick={() => handleToggle(t)}
                          title={t.enabled ? '停用' : '启用'}
                        >
                          <Power size={13} /> {t.enabled ? '停用' : '启用'}
                        </button>
                        <button
                          className="btn btn-ghost btn-sm"
                          disabled={busyId === t.id}
                          onClick={() => {
                            setEditing(t);
                            setModalOpen(true);
                          }}
                          title="编辑"
                        >
                          <Pencil size={13} />
                        </button>
                        <button
                          className="btn btn-danger btn-sm"
                          disabled={busyId === t.id}
                          onClick={() => handleDelete(t)}
                          title="删除"
                        >
                          <Trash2 size={13} />
                        </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {modalOpen && (
        <TunnelModal
          initial={editing}
          onClose={() => setModalOpen(false)}
          onSaved={async () => {
            setModalOpen(false);
            await refresh();
          }}
          onUnauthorized={onLogout}
        />
      )}
    </div>
  );
}

function TunnelModal({
  initial,
  onClose,
  onSaved,
  onUnauthorized,
}: {
  initial: TunnelView | null;
  onClose: () => void;
  onSaved: () => Promise<void>;
  onUnauthorized: () => void;
}) {
  const [localIP, setLocalIP] = useState(initial?.localIP || '127.0.0.1');
  const [localPort, setLocalPort] = useState(initial ? String(initial.localPort) : '');
  const [remoteIP, setRemoteIP] = useState(initial?.remoteIP || '0.0.0.0');
  const [remotePort, setRemotePort] = useState(initial ? String(initial.remotePort) : '');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const lp = Number(localPort);
    const rp = Number(remotePort);
    if (!Number.isInteger(lp) || lp < 1 || lp > 65535 || !Number.isInteger(rp) || rp < 1 || rp > 65535) {
      setError('端口号必须是 1-65535 之间的整数');
      return;
    }
    setSaving(true);
    setError('');
    try {
      const payload: TunnelInput = {
        localIP: localIP.trim() || '127.0.0.1',
        localPort: lp,
        remoteIP: remoteIP.trim() || '0.0.0.0',
        remotePort: rp,
        enabled: initial ? initial.enabled : true,
      };
      if (initial) {
        await api.updateTunnel(initial.id, payload);
      } else {
        await api.addTunnel(payload);
      }
      await onSaved();
    } catch (err: any) {
      if (err instanceof ApiError && err.status === 401) {
        onUnauthorized();
      } else {
        setError(err?.message || '保存失败');
      }
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <form className="modal-card" onClick={(e) => e.stopPropagation()} onSubmit={submit}>
        <h3 className="modal-title">{initial ? '编辑转发规则' : '添加转发规则'}</h3>
        {error && <div className="alert-err">{error}</div>}

        <div className="field">
          <label>本地服务地址 & 端口</label>
          <div className="form-grid">
            <input
              className="input mono"
              placeholder="127.0.0.1"
              value={localIP}
              onChange={(e) => setLocalIP(e.target.value)}
            />
            <input
              className="input mono"
              type="number"
              min={1}
              max={65535}
              placeholder="8000"
              value={localPort}
              onChange={(e) => setLocalPort(e.target.value)}
              required
            />
          </div>
        </div>

        <div className="field">
          <label>服务端暴露地址 & 端口</label>
          <div className="form-grid">
            <input
              className="input mono"
              placeholder="0.0.0.0"
              value={remoteIP}
              onChange={(e) => setRemoteIP(e.target.value)}
            />
            <input
              className="input mono"
              type="number"
              min={1}
              max={65535}
              placeholder="8000"
              value={remotePort}
              onChange={(e) => setRemotePort(e.target.value)}
              required
            />
          </div>
        </div>

        <div className="modal-foot">
          <button type="button" className="btn btn-ghost" onClick={onClose}>
            取消
          </button>
          <button type="submit" className="btn btn-primary" disabled={saving}>
            {saving ? '提交中...' : '保存并同步'}
          </button>
        </div>
      </form>
    </div>
  );
}

function ServerDashboard({ username, onLogout }: { username: string; onLogout: () => void }) {
  const [status, err, refresh] = useLiveStatus<ServerStatus>(() => api.serverStatus(), onLogout);
  const [busyId, setBusyId] = useState('');
  const [actionErr, setActionErr] = useState('');

  const handleKick = async (id: string) => {
    if (!confirm(`确定断开客户端会话 ${id} 吗？该会话下所有对外监听端口将立即关闭。`)) return;
    setBusyId(id);
    setActionErr('');
    try {
      await api.kickSession(id);
      await refresh();
    } catch (e: any) {
      if (e instanceof ApiError && e.status === 401) onLogout();
      else setActionErr(e?.message || '断开失败');
    } finally {
      setBusyId('');
    }
  };

  return (
    <div className="app-shell">
      <div className="topbar">
        <div className="topbar-left">
          <div className="brand">
            <div className="brand-icon"><ServerIcon size={18} /></div>
            <span>frit</span>
          </div>
          <span className="mode-pill">Server</span>
          <span className="badge badge-green"><span className="badge-dot" />运行中</span>
          {status?.startedAt && (
            <span style={{ fontSize: 12.5, color: 'var(--muted)' }}>
              已运行 {formatDuration(status.startedAt)}
            </span>
          )}
        </div>
        <div className="topbar-right">
          <span style={{ fontSize: 13, color: 'var(--muted)' }}>{username}</span>
          <button className="btn btn-ghost btn-sm" onClick={onLogout}>
            <LogOut size={14} /> 退出
          </button>
        </div>
      </div>

      {(err || actionErr) && <div className="alert-err">{actionErr || err}</div>}

      <div className="kpi-grid">
        <div className="kpi-card">
          <div className="kpi-label"><ServerIcon size={14} /> 主监听地址</div>
          <div className="kpi-value mono" style={{ fontSize: 15 }}>{status?.listenAddr || '-'}</div>
          <div className="kpi-sub">控制与数据复用端口</div>
        </div>
        <div className="kpi-card">
          <div className="kpi-label"><Wifi size={14} /> 在线客户端</div>
          <div className="kpi-value">{status?.sessions.length ?? 0}</div>
          <div className="kpi-sub">活跃转发端口：{status?.tunnelCount ?? 0}</div>
        </div>
        <div className="kpi-card">
          <div className="kpi-label"><Activity size={14} /> 活跃连接</div>
          <div className="kpi-value">{status?.activeConns ?? 0}</div>
          <div className="kpi-sub">全部转发实时连接数</div>
        </div>
        <div className="kpi-card">
          <div className="kpi-label">累计流量</div>
          <div className="kpi-value" style={{ fontSize: 16 }}>
            ↑ {formatBytes(status?.txBytes ?? 0)} / ↓ {formatBytes(status?.rxBytes ?? 0)}
          </div>
          <div className="kpi-sub">回传外部 / 外部进入</div>
        </div>
      </div>

      {!status || status.sessions.length === 0 ? (
        <div className="panel">
          <div className="empty-state">当前没有在线客户端连接。</div>
        </div>
      ) : (
        status.sessions.map((sess) => (
          <div className="panel" key={sess.id}>
            <div className="panel-head">
              <div>
                <div className="panel-title mono">
                  <span className="badge badge-green"><span className="badge-dot" />在线</span>
                  {sess.id}
                </div>
                <div className="session-meta" style={{ marginTop: 6 }}>
                  <span>来源: <span className="mono">{sess.remoteAddr}</span></span>
                  <span>在线: {formatDuration(sess.connectedAt)}</span>
                  <span>RTT: {sess.rttMs > 0 ? `${sess.rttMs} ms` : '-'}</span>
                  <span>活跃连接: {sess.activeConns}</span>
                  <span>流量: ↑ {formatBytes(sess.txBytes)} / ↓ {formatBytes(sess.rxBytes)}</span>
                </div>
              </div>
              <button
                className="btn btn-danger btn-sm"
                disabled={busyId === sess.id}
                onClick={() => handleKick(sess.id)}
              >
                <Unplug size={14} /> 断开会话
              </button>
            </div>

            {sess.tunnels.length === 0 ? (
              <div className="empty-state" style={{ padding: 20 }}>该客户端暂未绑定转发端口。</div>
            ) : (
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>ID</th>
                      <th>服务端监听</th>
                      <th>客户端目标</th>
                      <th>活跃连接</th>
                      <th>流量 (↑ / ↓)</th>
                    </tr>
                  </thead>
                  <tbody>
                    {sess.tunnels.map((t) => (
                      <tr key={t.id}>
                        <td className="mono" style={{ color: 'var(--muted)', fontSize: 12.5 }}>{t.id}</td>
                        <td className="mono" style={{ color: '#93b4ff' }}>{t.listenAddr}</td>
                        <td className="mono">{t.localIP}:{t.localPort}</td>
                        <td>{t.activeConns}</td>
                        <td className="mono" style={{ fontSize: 12.5 }}>
                          ↑ {formatBytes(t.txBytes)} / ↓ {formatBytes(t.rxBytes)}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        ))
      )}
    </div>
  );
}
