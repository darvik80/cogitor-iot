import { api } from '../../api/client';
import {
  EXTENSION_MAX_FILE_SIZE,
  SOURCE_MAX_PUT_BYTES,
  crc32Hex,
  splitInstallChunks,
} from './codec';

export {
  EXTENSION_CHUNK_SIZE,
  EXTENSION_MAX_FILE_SIZE,
  SAFE_CONSOLE_COMMANDS,
  SOURCE_MAX_GET_BYTES,
  SOURCE_MAX_PUT_BYTES,
  extensionPropertiesToFormFields,
  bytesToBase64,
  crc32,
  crc32Hex,
  deviceFeatures,
  findSourceEditorPanel,
  inferExtensionName,
  initialExtensionConfig,
  isValidExtensionName,
  normalizeExtensionState,
  parseAutostart,
  splitInstallChunks,
  textToUtf8Bytes,
  utf8BytesToText,
} from './codec';
export type { DeviceFeatures, ExtensionFormField, InstallChunk, SourceEditorPanel } from './codec';

export type RPCCall = {
  status?: string;
  code?: number | null;
  message?: string;
  data_json?: string | null;
};

export type ExtensionRpcResult<T> = {
  data: T;
  message: string;
  code: number;
};

export class ExtensionRpcError extends Error {
  readonly code: number;
  readonly rpcMessage: string;

  constructor(message: string, code: number, rpcMessage: string) {
    super(message);
    this.name = 'ExtensionRpcError';
    this.code = code;
    this.rpcMessage = rpcMessage;
  }
}

export async function extensionRpc<T>(
  deviceId: number,
  method: string,
  params: Record<string, unknown>,
): Promise<ExtensionRpcResult<T>> {
  const call = await api<RPCCall>(`/devices/${deviceId}/rpc`, {
    method: 'POST',
    body: JSON.stringify({ method, params }),
  });
  const code = typeof call.code === 'number' ? call.code : 0;
  const rpcMessage = call.message || call.status || 'failed';
  if (call.status !== 'ok') {
    const suffix = code !== 0 ? ` (code ${code})` : '';
    throw new ExtensionRpcError(`${rpcMessage}${suffix}`, code, rpcMessage);
  }
  const data = (call.data_json ? JSON.parse(call.data_json) : null) as T;
  return { data, message: rpcMessage, code };
}

export type InstallFileOptions = {
  deviceId: number;
  name: string;
  file: 'app' | 'json';
  bytes: Uint8Array;
  isCancelled: () => boolean;
  onProgress: (sent: number, total: number) => void;
};

export async function installExtensionFile(opts: InstallFileOptions): Promise<void> {
  const { deviceId, name, file, bytes, isCancelled, onProgress } = opts;
  if (bytes.length < 1 || bytes.length > EXTENSION_MAX_FILE_SIZE) {
    throw new Error(`File size must be between 1 and ${EXTENSION_MAX_FILE_SIZE} bytes`);
  }

  const chunks = splitInstallChunks(bytes);
  onProgress(0, chunks.length);

  await extensionRpc(deviceId, 'extension', {
    action: 'install-begin',
    name,
    file,
    size: bytes.length,
    crc32: crc32Hex(bytes),
  });

  try {
    for (const chunk of chunks) {
      if (isCancelled()) {
        throw new Error('cancelled');
      }
      await extensionRpc(deviceId, 'extension', {
        action: 'install-chunk',
        seq: chunk.seq,
        crc32: chunk.crc32,
        data: chunk.data,
      });
      onProgress(chunk.seq + 1, chunks.length);
    }

    if (isCancelled()) {
      throw new Error('cancelled');
    }

    await extensionRpc(deviceId, 'extension', { action: 'install-end' });
  } catch (err) {
    // Best-effort abort so the device does not wait 30s to clean up the temp file.
    try {
      await extensionRpc(deviceId, 'extension', { action: 'install-abort' });
    } catch {
      /* ignore abort errors */
    }
    throw err;
  }
}

export type SourceGetResult = {
  text: string;
  size: number;
  crc32?: string;
};

export async function fetchExtensionSource(deviceId: number, name: string): Promise<SourceGetResult> {
  const res = await extensionRpc<{ text?: string; size?: number; crc32?: string } | null>(deviceId, 'extension', {
    action: 'source-get',
    name,
  });
  const text = typeof res.data?.text === 'string' ? res.data.text : '';
  const size = typeof res.data?.size === 'number' ? res.data.size : new TextEncoder().encode(text).length;
  return {
    text,
    size,
    crc32: typeof res.data?.crc32 === 'string' ? res.data.crc32 : undefined,
  };
}

export type PutSourceOptions = {
  deviceId: number;
  name: string;
  text: string;
  isCancelled?: () => boolean;
  onProgress?: (sent: number, total: number) => void;
};

/** Upload script via source-begin/chunk/end (embed §5.10). Empty text is allowed (clears file). */
export async function putExtensionSource(opts: PutSourceOptions): Promise<void> {
  const { deviceId, name, text, isCancelled, onProgress } = opts;
  const bytes = new TextEncoder().encode(text);
  if (bytes.length > SOURCE_MAX_PUT_BYTES) {
    throw new Error(`Script exceeds ${SOURCE_MAX_PUT_BYTES} bytes`);
  }

  const chunks = splitInstallChunks(bytes);
  onProgress?.(0, Math.max(chunks.length, 1));

  await extensionRpc(deviceId, 'extension', {
    action: 'source-begin',
    name,
    size: bytes.length,
    crc32: crc32Hex(bytes),
  });

  try {
    for (const chunk of chunks) {
      if (isCancelled?.()) throw new Error('cancelled');
      await extensionRpc(deviceId, 'extension', {
        action: 'source-chunk',
        seq: chunk.seq,
        crc32: chunk.crc32,
        data: chunk.data,
      });
      onProgress?.(chunk.seq + 1, chunks.length);
    }
    // Empty script: begin with size 0, then end (no chunks).
    if (!chunks.length) onProgress?.(1, 1);
    if (isCancelled?.()) throw new Error('cancelled');
    await extensionRpc(deviceId, 'extension', { action: 'source-end' });
  } catch (err) {
    try {
      await extensionRpc(deviceId, 'extension', { action: 'source-abort' });
    } catch {
      /* ignore */
    }
    throw err;
  }
}
