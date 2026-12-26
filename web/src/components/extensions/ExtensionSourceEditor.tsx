import { useEffect, useRef, useState } from 'react';
import { useT } from '../../i18n/I18nContext';
import { formatBytes } from '../../utils/format';
import { errorMsg, useToast } from '../Toast';
import {
  SOURCE_MAX_PUT_BYTES,
  fetchExtensionSource,
  putExtensionSource,
  type SourceEditorPanel,
} from './protocol';

export function ExtensionSourceEditor({
  deviceId,
  extensionName,
  panel,
  canEdit,
}: {
  deviceId: number;
  extensionName: string;
  panel: SourceEditorPanel;
  canEdit: boolean;
}) {
  const t = useT();
  const toast = useToast();
  const [text, setText] = useState('');
  const [baseline, setBaseline] = useState('');
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [progress, setProgress] = useState<{ sent: number; total: number } | null>(null);
  const cancelledRef = useRef(false);

  const bytes = new TextEncoder().encode(text).length;
  const dirty = text !== baseline;
  const tooLarge = bytes > SOURCE_MAX_PUT_BYTES;

  const load = async () => {
    setLoading(true);
    setError('');
    try {
      const src = await fetchExtensionSource(deviceId, extensionName);
      setText(src.text);
      setBaseline(src.text);
    } catch (e) {
      setError(errorMsg(e));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    let live = true;
    setLoading(true);
    setError('');
    fetchExtensionSource(deviceId, extensionName)
      .then((src) => {
        if (!live) return;
        setText(src.text);
        setBaseline(src.text);
      })
      .catch((e) => {
        if (live) setError(errorMsg(e));
      })
      .finally(() => {
        if (live) setLoading(false);
      });
    return () => {
      live = false;
    };
  }, [deviceId, extensionName]);

  const save = async () => {
    if (!canEdit || saving || tooLarge) return;
    cancelledRef.current = false;
    setSaving(true);
    setError('');
    setProgress({ sent: 0, total: 1 });
    try {
      await putExtensionSource({
        deviceId,
        name: extensionName,
        text,
        isCancelled: () => cancelledRef.current,
        onProgress: (sent, total) => setProgress({ sent, total }),
      });
      setBaseline(text);
      toast.success(t('extensions.editorSaved'));
      await load();
    } catch (e) {
      if (errorMsg(e) !== 'cancelled') {
        setError(errorMsg(e));
        toast.error(errorMsg(e));
      }
    } finally {
      setSaving(false);
      setProgress(null);
    }
  };

  const title = panel.title || 'main.lua';

  return (
    <div className="mt-3">
      <div className="d-flex flex-wrap align-items-center justify-content-between gap-2 mb-2">
        <h3 className="h6 text-uppercase muted mb-0">
          {t('extensions.editor')} · <span className="mono normal-case">{title}</span>
          {panel.lang ? <span className="badge text-bg-light text-dark ms-2 normal-case">{panel.lang}</span> : null}
        </h3>
        <div className="d-flex flex-wrap gap-2 align-items-center">
          <span className={`small mono ${tooLarge ? 'text-danger' : 'muted'}`}>
            {formatBytes(bytes)} / {formatBytes(SOURCE_MAX_PUT_BYTES)}
          </span>
          <button
            type="button"
            className="btn btn-outline-secondary btn-sm"
            disabled={loading || saving}
            onClick={() => void load()}
          >
            {t('extensions.editorReload')}
          </button>
          <button
            type="button"
            className="btn btn-primary btn-sm"
            disabled={!canEdit || loading || saving || !dirty || tooLarge}
            onClick={() => void save()}
          >
            {saving ? '…' : t('extensions.editorSave')}
          </button>
        </div>
      </div>

      {error && <div className="alert alert-danger py-2 small">{error}</div>}
      {tooLarge && <div className="alert alert-warning py-2 small">{t('extensions.editorTooLarge', { max: formatBytes(SOURCE_MAX_PUT_BYTES) })}</div>}
      {progress && (
        <div className="small muted mb-2">
          {t('extensions.editorUploading', { sent: progress.sent, total: progress.total })}
        </div>
      )}
      {loading ? (
        <p className="muted small">{t('common.loading')}</p>
      ) : (
        <textarea
          className="form-control mono small"
          style={{ minHeight: 280, whiteSpace: 'pre', tabSize: 2 }}
          spellCheck={false}
          value={text}
          disabled={!canEdit || saving}
          onChange={(e) => setText(e.target.value)}
          placeholder={t('extensions.editorPlaceholder')}
        />
      )}
      <p className="small muted mt-2 mb-0">{t('extensions.editorHint')}</p>
    </div>
  );
}
