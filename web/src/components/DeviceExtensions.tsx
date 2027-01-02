import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react';
import { useAuth } from '../auth/AuthContext';
import { useT } from '../i18n/I18nContext';
import type { PluginFormField } from '../types';
import { formatBytes } from '../utils/format';
import { PluginForm } from './PluginForm';
import { errorMsg, useToast } from './Toast';
import { ExtensionConsole } from './extensions/ExtensionConsole';
import { ExtensionInstallModal } from './extensions/ExtensionInstallModal';
import { ExtensionSourceEditor } from './extensions/ExtensionSourceEditor';
import { extensionRpc, parseAutostart } from './extensions/protocol';
import {
  extensionPropertiesToFormFields,
  configFits,
  configSetRequest,
  detectExtensionProtocol,
  deviceFeatures,
  EMBED_CONFIG_MAX_BYTES,
  findSourceEditorPanel,
  initialExtensionConfig,
  isCoreExtension,
  normalizeExtensionState,
  normalizeReportedApps,
  readLifecycleCaps,
  STM32_CONFIG_MAX_BYTES,
  stm32ConfigSupported,
  transportState,
} from './extensions/codec';

// Dynamic extensions on the device. Which controls exist comes from reported.features:
// "extensions" gives list/start/stop/install/details, "rpc" gives the console. Protocol
// (stm32 vs embed) only changes which RPC shape carries config/autostart; optional chrome
// (transport switch) appears when the device reports those capabilities. Builtin extensions
// stay in the image — no Create/Destroy/Update; Remove is for external only.
// Start/Stop/Restart are per card and come from the device's own canStart/canStop flags: a card
// without a verb shows no button for it, because the firmware would only answer an error.

type ExtensionListItem = {
  name: string;
  state: string;
  ram: number;
  refs: number;
  kind?: string;
  role?: string;
  version?: string;
  canStart?: boolean;
  canStop?: boolean;
};

type ExtensionManifest = {
  name: string;
  title?: string;
  version?: string;
  kind?: string;
  lang?: string;
  abi?: number;
  description?: string;
  exports?: string[];
  dependsOn?: string;
  softDepends?: string[];
  properties?: unknown[];
  ui?: unknown;
};

type ExtensionInfo = {
  name: string;
  kind?: string;
  state: string;
  ram: number;
  refs: number;
  dependsOn?: string;
  softDepends?: string[];
  manifest?: ExtensionManifest;
  config?: Record<string, unknown>;
};

function resolveDependsOn(info: ExtensionInfo): string | undefined {
  for (const raw of [info.dependsOn, info.manifest?.dependsOn]) {
    const v = typeof raw === 'string' ? raw.trim() : '';
    if (v) return v;
  }
  return undefined;
}

function resolveSoftDepends(info: ExtensionInfo): string[] {
  const pick = (raw: unknown): string[] =>
    Array.isArray(raw)
      ? raw.filter((d): d is string => typeof d === 'string' && !!d.trim()).map((d) => d.trim())
      : [];
  const top = pick(info.softDepends);
  if (top.length) return top;
  return pick(info.manifest?.softDepends);
}

function stateBadgeClass(state: string): string {
  switch (state) {
    case 'running':
      return 'badge text-bg-success';
    case 'failed':
      return 'badge text-bg-danger';
    case 'missing':
      return 'badge text-bg-warning';
    default:
      return 'badge text-bg-secondary';
  }
}

type Row = {
  name: string;
  state: string;
  ram: number | null;
  refs: number | null;
  kind?: string;
  role?: string;
  version?: string;
  canStart: boolean;
  canStop: boolean;
};
type SubView = 'list' | 'console';

export function DeviceExtensions({
  deviceId,
  online,
  reported,
  lastSeenAt,
  canWrite,
}: {
  deviceId: number;
  online: boolean;
  reported?: Record<string, unknown>;
  lastSeenAt?: number | null;
  canWrite: boolean;
}) {
  const t = useT();
  const toast = useToast();
  const protocol = detectExtensionProtocol(reported);
  const features = deviceFeatures(reported);
  const transport = transportState(reported);
  const reportedRows = normalizeReportedApps(reported?.apps);

  const [subView, setSubView] = useState<SubView>(features.extensions ? 'list' : 'console');
  // The page keeps this instance alive across devices, so a "list" left by an extensions
  // device must not strand an rpc-only one, which has no list button to switch back.
  const view: SubView = features.extensions ? subView : 'console';
  const [extensions, setExtensions] = useState<ExtensionListItem[] | null>(null);
  const [versions, setVersions] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState('');
  const [openName, setOpenName] = useState<string | null>(null);
  const [installTarget, setInstallTarget] = useState<{ name?: string; state?: string } | null>(null);

  // RPC needs the device online and a write role (the RPC route is write-only).
  const actionsEnabled = online && canWrite;

  const loadList = useCallback(async () => {
    if (!actionsEnabled || !features.extensions) return;
    setLoading(true);
    try {
      const res = await extensionRpc<{ extensions?: ExtensionListItem[] }>(deviceId, 'extension', { action: 'list' });
      setExtensions(Array.isArray(res.data?.extensions) ? res.data.extensions : []);
      setError('');
    } catch (e) {
      setError(errorMsg(e));
    } finally {
      setLoading(false);
    }
  }, [deviceId, actionsEnabled, features.extensions]);

  useEffect(() => {
    void loadList();
  }, [loadList]);

  // Read-only mode (offline or viewer role): show the last state the device reported.
  const rows: Row[] = actionsEnabled
    ? (extensions ?? []).map((a) => ({
        name: a.name,
        state: normalizeExtensionState(a.state),
        ram: a.ram,
        refs: a.refs,
        kind: a.kind,
        role: a.role,
        version: a.version,
        ...readLifecycleCaps(a),
      }))
    : reportedRows.map((r) => ({
        name: r.name,
        state: r.state,
        ram: r.ram ?? null,
        refs: null,
        kind: r.kind,
        role: r.role,
        version: r.version,
        canStart: r.canStart,
        canStop: r.canStop,
      }));

  const running = rows.filter((r) => r.state === 'running');
  const ramTotal = running.reduce((sum, r) => sum + (r.ram ?? 0), 0);
  const activeTransport = transport.active;

  const runAction = async (name: string, action: 'start' | 'stop' | 'restart' | 'create') => {
    setBusy(`${name}:${action}`);
    let scheduled = false;
    try {
      const res = await extensionRpc(deviceId, 'extension', { action, name });
      if (res.message === 'scheduled') {
        scheduled = true;
        toast.info(t('extensions.scheduled', { name }));
      }
    } catch (e) {
      toast.error(errorMsg(e));
    } finally {
      setBusy('');
      if (scheduled) {
        // Transport extensions (coap/mqtt) unload ~400ms after replying.
        window.setTimeout(() => void loadList(), 800);
      } else {
        await loadList();
      }
    }
  };

  const switchTransport = async (to: string) => {
    if (!window.confirm(t('extensions.transportConfirm', { name: to }))) return;
    setBusy(`transport:${to}`);
    try {
      await extensionRpc(deviceId, 'extension', { action: 'transport.set', transport: to });
      toast.info(t('extensions.transportScheduled', { name: to }));
      window.setTimeout(() => void loadList(), 5000);
    } catch (e) {
      const code = (e as { code?: number }).code;
      if (code === 408) {
        // Spec §6.2: a timeout does not mean failure; check the active transport later.
        toast.info(t('extensions.transport408'));
        window.setTimeout(() => void loadList(), 60000);
      } else {
        toast.error(errorMsg(e));
      }
    } finally {
      setBusy('');
    }
  };

  // Stop/restart guards are capability-based, not firmware-family-based. These reasons only apply
  // to a card that can stop: one without the verb shows no button at all (see renderActions).
  const stopBlock = (r: Row): string => {
    if (activeTransport && r.name === activeTransport) return t('extensions.stopBlockedTransport');
    if (isCoreExtension(r.role)) return t('extensions.stopBlockedIot');
    if ((r.refs ?? 0) > 0) return t('extensions.stopBlockedRefs', { n: r.refs ?? 0 });
    return '';
  };

  const recordVersion = useCallback((name: string, version?: string) => {
    if (!version) return;
    setVersions((cur) => (cur[name] === version ? cur : { ...cur, [name]: version }));
  }, []);

  const lastSeenText = lastSeenAt ? new Date(lastSeenAt).toLocaleString() : '—';

  const renderActions = (r: Row) => {
    const locked = !actionsEnabled || !!busy || !!installTarget;
    const isRunning = r.state === 'running';
    const stopReason = stopBlock(r);
    const stopDisabled = locked || !!stopReason;
    const isBuiltin = r.kind === 'builtin';
    const isTransport = !!activeTransport && (r.name === activeTransport || transport.available.includes(r.name));
    const btn = (cls: string, disabled: boolean, onClick: () => void, label: string, key: string) => (
      <button key={key} type="button" className={`btn btn-sm ${cls}`} disabled={disabled} onClick={onClick}>
        {label}
      </button>
    );

    const buttons: ReactNode[] = [];
    buttons.push(btn('btn-outline-secondary', !actionsEnabled || !!busy, () => setOpenName(r.name), t('extensions.details'), 'details'));

    // Transport extensions are switched with transport.set, never stopped or started directly.
    if (isTransport) return buttons;

    if (r.state === 'missing') {
      // Builtin instances are always present in the image; Create is for external only.
      if (!isBuiltin) buttons.push(btn('btn-outline-success', locked, () => void runAction(r.name, 'create'), t('extensions.create'), 'create'));
      return buttons;
    }

    if (!isRunning) {
      if (!isCoreExtension(r.role) && !isBuiltin) {
        buttons.push(btn('btn-outline-secondary', locked, () => setInstallTarget({ name: r.name, state: r.state }), t('extensions.update'), 'update'));
      }
      if (r.canStart) {
        buttons.push(btn('btn-outline-success', locked, () => void runAction(r.name, 'start'), busy === `${r.name}:start` ? '…' : t('extensions.start'), 'start'));
      }
      return buttons;
    }

    // A running card whose firmware has no stop verb cannot be taken down, so say so by omission.
    if (!r.canStop) return buttons;
    buttons.push(
      <span key="stop" className="d-inline-block" title={stopReason || undefined}>
        <button type="button" className="btn btn-sm btn-outline-danger" disabled={stopDisabled} onClick={() => void runAction(r.name, 'stop')}>
          {busy === `${r.name}:stop` ? '…' : t('extensions.stop')}
        </button>
      </span>,
    );
    // restart = stop + start on the device, so it needs both verbs and the same stop guards
    if (r.canStart) {
      buttons.push(
        <span key="restart" className="d-inline-block" title={stopReason || undefined}>
          <button type="button" className="btn btn-sm btn-outline-primary" disabled={stopDisabled} onClick={() => void runAction(r.name, 'restart')}>
            {busy === `${r.name}:restart` ? '…' : t('extensions.restart')}
          </button>
        </span>,
      );
    }
    return buttons;
  };

  return (
    <div className="panel">
      <div className="d-flex flex-wrap align-items-center justify-content-between gap-2 mb-3">
        <div className="d-flex align-items-center gap-2">
          <div className="btn-group btn-group-sm" role="group">
            {features.extensions && (
              <button
                type="button"
                className={`btn ${view === 'list' ? 'btn-primary' : 'btn-outline-secondary'}`}
                onClick={() => setSubView('list')}
              >
                {t('device.extensions')}
              </button>
            )}
            {features.rpc && (
              <button
                type="button"
                className={`btn ${view === 'console' ? 'btn-primary' : 'btn-outline-secondary'}`}
                onClick={() => setSubView('console')}
              >
                {t('extensions.console')}
              </button>
            )}
          </div>
        </div>

        {features.extensions && (
          <div className="d-flex flex-wrap align-items-center gap-3 small">
            <span>{t('extensions.summary', { running: running.length, total: rows.length })}</span>
            <span className="mono">{t('extensions.ram', { kb: (ramTotal / 1024).toFixed(1) })}</span>
            {actionsEnabled && view === 'list' && (
              <div className="d-flex gap-2">
                <button
                  type="button"
                  className="btn btn-primary btn-sm"
                  disabled={!!busy || !!installTarget}
                  onClick={() => setInstallTarget({})}
                >
                  {t('extensions.installBtn')}
                </button>
                <button
                  type="button"
                  className="btn btn-outline-secondary btn-sm"
                  disabled={loading || !!installTarget}
                  onClick={() => void loadList()}
                >
                  {t('common.refresh')}
                </button>
              </div>
            )}
          </div>
        )}
      </div>

      {!actionsEnabled && (
        <p className="small muted mb-2">
          {online ? t('extensions.viewerReadOnly') : `${t('extensions.offlineReadOnly')} ${t('extensions.lastSeen', { time: lastSeenText })}`}
        </p>
      )}

      {!features.extensions && features.rpc && (
        <p className="small muted mb-2">{t('extensions.rpcOnlyHint')}</p>
      )}

      {features.extensions && transport.available.length > 0 && (
        <div className="d-flex flex-wrap align-items-center gap-2 mb-3 small">
          <span className="muted">{t('extensions.transport')}:</span>
          {transport.available.map((name) => (
            <button
              key={name}
              type="button"
              className={`btn btn-sm mono ${name === activeTransport ? 'btn-success' : 'btn-outline-secondary'}`}
              disabled={!actionsEnabled || name === activeTransport || !!busy}
              onClick={() => void switchTransport(name)}
            >
              {name}
              {name === activeTransport ? ` · ${t('extensions.transportActive')}` : ''}
            </button>
          ))}
        </div>
      )}

      {view === 'console' ? (
        <ExtensionConsole deviceId={deviceId} disabled={!actionsEnabled || !!installTarget} />
      ) : (
        <>
          {error && <div className="alert alert-danger py-2 small">{error}</div>}
          {loading && !extensions && <p className="muted small">{t('common.loading')}</p>}

          {!!rows.length && (
            <div className="table-responsive">
              <table className="table table-sm align-middle mb-0">
                <thead>
                  <tr>
                    <th>{t('extensions.colName')}</th>
                    <th>{t('extensions.colKind')}</th>
                    <th>{t('extensions.colVersion')}</th>
                    <th>{t('extensions.colState')}</th>
                    <th>{t('extensions.colRam')}</th>
                    <th>{t('extensions.colRefs')}</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((r) => (
                    <tr key={r.name}>
                      <td className="mono">{r.name}</td>
                      <td>
                        {r.kind ? <span className="badge text-bg-light text-dark">{r.kind}</span> : <span className="muted">—</span>}
                      </td>
                      <td className="mono small muted">{r.version ?? versions[r.name] ?? '—'}</td>
                      <td>
                        <span className={stateBadgeClass(r.state)}>{r.state}</span>
                      </td>
                      <td className="mono">{r.ram === null ? '—' : formatBytes(r.ram)}</td>
                      <td className="mono">{r.refs ?? '—'}</td>
                      <td>
                        <div className="d-flex flex-wrap justify-content-end gap-1">{renderActions(r)}</div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}

          {!rows.length && !loading && !error && <p className="muted small mb-0">{t('extensions.empty')}</p>}
        </>
      )}

      {openName && (
        <ExtensionDetails
          deviceId={deviceId}
          name={openName}
          protocol={protocol}
          canEdit={actionsEnabled}
          state={rows.find((r) => r.name === openName)?.state ?? 'stopped'}
          onOpenExtension={setOpenName}
          onChanged={loadList}
          onClose={() => setOpenName(null)}
        />
      )}

      {installTarget && (
        <ExtensionInstallModal
          deviceId={deviceId}
          initialName={installTarget.name}
          existingState={installTarget.state}
          onInstalled={async (name, version) => {
            recordVersion(name, version);
            await loadList();
          }}
          onClose={() => setInstallTarget(null)}
        />
      )}
    </div>
  );
}

function ExtensionDetails({
  deviceId,
  name,
  protocol,
  canEdit,
  state,
  onOpenExtension,
  onChanged,
  onClose,
}: {
  deviceId: number;
  name: string;
  protocol: 'stm32' | 'embed';
  canEdit: boolean;
  state: string;
  onOpenExtension: (name: string) => void;
  onChanged: () => Promise<void>;
  onClose: () => void;
}) {
  const t = useT();
  const toast = useToast();
  const platformTz = useAuth().settings?.timezone || 'UTC';
  const [info, setInfo] = useState<ExtensionInfo | null>(null);
  const [values, setValues] = useState<Record<string, unknown>>({});
  const [autostart, setAutostart] = useState<boolean | undefined>(undefined);
  // undefined while loading; false when extension-config cannot store config (older STM32).
  const [configSupported, setConfigSupported] = useState<boolean | undefined>(undefined);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const res = await extensionRpc<ExtensionInfo | null>(deviceId, 'extension', { action: 'info', name });
        const data = res.data;
        if (!data) throw new Error('empty extension info');
        if (cancelled) return;
        setInfo(data);
        // Spec: config ?? default (including nested object field defaults).
        setValues(initialExtensionConfig(data.manifest?.properties, data.config));

        // Prefer extension-config when the firmware has it (autostart + STM32 config slot).
        // Embed may reject the method; then config is saved via extension/config-set only.
        try {
          const cfgRes = await extensionRpc<unknown>(deviceId, 'extension-config', { name, action: 'get' });
          if (!cancelled) {
            setAutostart(parseAutostart(cfgRes.data, name));
            setConfigSupported(stm32ConfigSupported(cfgRes.data));
          }
        } catch {
          if (!cancelled && protocol === 'stm32') setConfigSupported(false);
        }
      } catch (e) {
        if (!cancelled) setError(errorMsg(e));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [deviceId, name, protocol]);

  const kind = info?.manifest?.kind ?? info?.kind;
  const dependsOn = info ? resolveDependsOn(info) : undefined;
  const softDepends = info ? resolveSoftDepends(info) : [];
  const formFields = useMemo(
    () => extensionPropertiesToFormFields(info?.manifest?.properties) as PluginFormField[],
    [info?.manifest?.properties],
  );
  const editorPanel = useMemo(() => findSourceEditorPanel(info?.manifest), [info?.manifest]);
  const isBuiltin = kind === 'builtin';
  const canRemove = !isBuiltin && state !== 'running';
  const hasEditable = formFields.length > 0 || autostart !== undefined;
  const depChip = (name: string, cls: string) => (
    <button key={name} type="button" className={`badge border-0 mono ${cls}`} onClick={() => onOpenExtension(name)}>
      {name}
    </button>
  );
  // Older STM32 without a config object on get: show values, but do not allow edits.
  // Embed saves via extension/config-set and does not depend on extension-config.
  const configLocked = protocol === 'stm32' && configSupported !== true;
  const configMax = protocol === 'embed' ? EMBED_CONFIG_MAX_BYTES : STM32_CONFIG_MAX_BYTES;

  const save = async () => {
    setBusy(true);
    try {
      // Keep empty strings (timezone "" = platform/local); drop only nullish.
      const config: Record<string, unknown> = {};
      for (const f of formFields) {
        const v = values[f.key];
        if (v !== undefined && v !== null) config[f.key] = v;
      }
      if (!configFits(config, configMax)) {
        toast.error(t('extensions.configTooLarge', { max: configMax }));
        return;
      }
      const req = configSetRequest(protocol, name, config, autostart);
      await extensionRpc(deviceId, req.method, req.params);
      toast.success(t('extensions.saved'));
      await onChanged();
    } catch (e) {
      toast.error(errorMsg(e));
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    if (isBuiltin) return;
    if (!window.confirm(t('extensions.confirmRemove', { name }))) return;
    setBusy(true);
    try {
      await extensionRpc(deviceId, 'extension', { action: 'remove', name });
      await onChanged();
      onClose();
    } catch (e) {
      toast.error(errorMsg(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="modal d-block" style={{ backgroundColor: 'rgba(0,0,0,0.5)' }} onClick={onClose}>
      <div className="modal-dialog modal-lg" onClick={(e) => e.stopPropagation()}>
        <div className="modal-content">
          <div className="modal-header">
            <h5 className="modal-title">
              <span className="mono">{name}</span>
              {info?.manifest?.version && <span className="badge text-bg-secondary ms-2">{info.manifest.version}</span>}
              {kind && <span className="badge text-bg-light text-dark ms-2">{kind}</span>}
            </h5>
            <button type="button" className="btn-close" aria-label={t('common.close')} onClick={onClose} />
          </div>
          <div className="modal-body">
            {error && <div className="alert alert-danger py-2 small">{error}</div>}
            {!info && !error && <p className="muted small">{t('common.loading')}</p>}
            {info && (
              <>
                {configLocked && (
                  <div className="alert alert-warning py-2 small">{t('extensions.configUnsupported')}</div>
                )}
                {info.manifest?.title && <div className="fw-semibold mb-1">{info.manifest.title}</div>}
                {info.manifest?.description && <p className="small muted mb-3">{info.manifest.description}</p>}

                <div className="row g-3 mb-3 small">
                  <div className="col-md-4">
                    <div className="muted mb-1">{t('extensions.exports')}</div>
                    <div className="d-flex flex-wrap gap-1">
                      {(info.manifest?.exports ?? []).map((e) => (
                        <span key={e} className="badge text-bg-secondary mono">{e}</span>
                      ))}
                      {!(info.manifest?.exports ?? []).length && <span className="muted">—</span>}
                    </div>
                  </div>
                  <div className="col-md-4">
                    <div className="muted mb-1">{t('extensions.dependsOn')}</div>
                    <div className="d-flex flex-wrap gap-1">
                      {dependsOn ? depChip(dependsOn, 'text-bg-warning text-dark') : <span className="muted">—</span>}
                    </div>
                  </div>
                  <div className="col-md-4">
                    <div className="muted mb-1">{t('extensions.softDepends')}</div>
                    <div className="d-flex flex-wrap gap-1">
                      {softDepends.length
                        ? softDepends.map((d) => depChip(d, 'text-bg-info'))
                        : <span className="muted">—</span>}
                    </div>
                  </div>
                  <div className="col-md-4">
                    <div className="muted mb-1">{t('extensions.colRefs')}</div>
                    <span className="mono">{info.refs ?? 0}</span>
                  </div>
                  {info.manifest?.lang && (
                    <div className="col-md-4">
                      <div className="muted mb-1">{t('extensions.lang')}</div>
                      <span className="mono">
                        {info.manifest.lang}
                        {info.manifest.abi !== undefined ? ` · ABI ${info.manifest.abi}` : ''}
                      </span>
                    </div>
                  )}
                  {autostart !== undefined && (
                    <div className="col-md-4">
                      <div className="muted mb-1">{t('extensions.autostart')}</div>
                      <div className="form-check form-switch">
                        <input
                          id="extension-autostart-toggle"
                          className="form-check-input"
                          type="checkbox"
                          role="switch"
                          checked={autostart}
                          disabled={!canEdit || busy || configLocked}
                          onChange={(e) => setAutostart(e.target.checked)}
                        />
                        <label className="form-check-label small" htmlFor="extension-autostart-toggle">
                          {autostart ? t('extensions.autostartOn') : t('extensions.autostartOff')}
                        </label>
                      </div>
                    </div>
                  )}
                </div>

                <h3 className="h6 text-uppercase muted">{t('extensions.properties')}</h3>
                {!formFields.length && <p className="small muted mb-0">{t('extensions.noProperties')}</p>}
                {!!formFields.length && (
                  <fieldset disabled={!canEdit || busy || configLocked} className="border-0 p-0 m-0">
                    <PluginForm
                      fields={formFields}
                      value={values}
                      onChange={setValues}
                      root={values}
                      platformTz={platformTz}
                      idPrefix={`extension-${name}`}
                    />
                  </fieldset>
                )}

                {editorPanel && (
                  <ExtensionSourceEditor
                    deviceId={deviceId}
                    extensionName={name}
                    panel={editorPanel}
                    canEdit={canEdit && !busy}
                  />
                )}
              </>
            )}
          </div>
          <div className="modal-footer justify-content-between">
            <span>
              {!isBuiltin && (
                <span className="d-inline-block" title={state === 'running' ? t('extensions.removeNeedsStopped') : undefined}>
                  <button type="button" className="btn btn-outline-danger btn-sm" disabled={!canEdit || !canRemove || busy || !info} onClick={() => void remove()}>
                    {t('extensions.remove')}
                  </button>
                </span>
              )}
            </span>
            <div className="d-flex gap-2">
              <button type="button" className="btn btn-secondary" onClick={onClose}>{t('common.close')}</button>
              {hasEditable && (
                <button type="button" className="btn btn-primary" disabled={!canEdit || busy || !info || configLocked} onClick={() => void save()}>
                  {t('common.save')}
                </button>
              )}
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}
