import test from 'node:test';
import assert from 'node:assert/strict';
import {
  EXTENSION_CHUNK_SIZE,
  SAFE_CONSOLE_COMMANDS,
  crc32Hex,
  inferExtensionName,
  isValidExtensionName,
  normalizeExtensionState,
  parseAutostart,
  splitInstallChunks,
  detectExtensionProtocol,
  deviceFeatures,
  normalizeReportedApps,
  transportState,
  configSetRequest,
  configFits,
  extensionPropertiesToFormFields,
  initialExtensionConfig,
  isCoreExtension,
  findSourceEditorPanel,
  readLifecycleCaps,
  SOURCE_MAX_PUT_BYTES,
  EMBED_CONFIG_MAX_BYTES,
  STM32_CONFIG_MAX_BYTES,
  stm32ConfigSupported,
} from './codec.ts';
import { en } from '../../i18n/en.ts';
import { ru } from '../../i18n/ru.ts';

test('crc32Hex matches IEEE 802.3 standard vector', () => {
  const bytes = new TextEncoder().encode('123456789');
  assert.equal(crc32Hex(bytes), 'cbf43926');
  assert.equal(crc32Hex(new Uint8Array(0)), '00000000');
});

test('splitInstallChunks splits into 192-byte base64 chunks with per-chunk crc32', () => {
  const payload = new Uint8Array(400);
  for (let i = 0; i < payload.length; i++) payload[i] = i & 0xff;
  const chunks = splitInstallChunks(payload);
  assert.equal(chunks.length, 3);
  assert.equal(chunks[0].seq, 0);
  assert.equal(chunks[1].seq, 1);
  assert.equal(chunks[2].seq, 2);
  assert.equal(chunks[0].data.length, 256); // 192 raw bytes = 256 base64 chars
  assert.equal(chunks[0].crc32, crc32Hex(payload.subarray(0, EXTENSION_CHUNK_SIZE)));
  assert.equal(chunks[2].crc32, crc32Hex(payload.subarray(EXTENSION_CHUNK_SIZE * 2)));
});

test('isValidExtensionName enforces [a-z0-9_-]{1,15} and rejects iot', () => {
  assert.equal(isValidExtensionName('site'), true);
  assert.equal(isValidExtensionName('my_app-2'), true);
  assert.equal(isValidExtensionName('iot'), false);
  assert.equal(isValidExtensionName(''), false);
  assert.equal(isValidExtensionName('Site'), false);
  assert.equal(isValidExtensionName('a'.repeat(16)), false);
});

test('inferExtensionName strips extensions and version suffixes', () => {
  assert.equal(inferExtensionName('site-1.0.1.app'), 'site');
  assert.equal(inferExtensionName('coap_v2.json'), 'coap');
  assert.equal(inferExtensionName('store.app'), 'store');
});

test('parseAutostart handles both current map and target boolean formats', () => {
  assert.equal(parseAutostart({ autostart: { site: true, coap: false } }, 'site'), true);
  assert.equal(parseAutostart({ autostart: { site: true, coap: false } }, 'coap'), false);
  assert.equal(parseAutostart({ name: 'site', autostart: true, config: {} }, 'site'), true);
  assert.equal(parseAutostart({}, 'site'), undefined);
});

test('SAFE_CONSOLE_COMMANDS excludes forbidden commands', () => {
  for (const cmd of SAFE_CONSOLE_COMMANDS) {
    assert.ok(!/^(PUT|D|END|ABORT|RM|REBOOT)\b/i.test(cmd), `forbidden command in hints: ${cmd}`);
  }
});

test('all extensions.* i18n keys exist in both en and ru', () => {
  const enKeys = Object.keys(en).filter((k) => k.startsWith('extensions.')).sort();
  const ruKeys = Object.keys(ru).filter((k) => k.startsWith('extensions.')).sort();
  assert.deepEqual(enKeys, ruKeys);
});

test('detectExtensionProtocol: embed when transport block is present, stm32 otherwise', () => {
  assert.equal(detectExtensionProtocol({ transport: { active: 'coap', available: ['coap', 'mqtt'] } }), 'embed');
  assert.equal(detectExtensionProtocol({ apps: { http: 'running' } }), 'stm32');
  assert.equal(detectExtensionProtocol(undefined), 'stm32');
});

test('deviceFeatures: rpc opens the console, extensions opens the manager', () => {
  assert.deepEqual(deviceFeatures({ features: ['extensions', 'rpc'] }), { extensions: true, rpc: true });
  assert.deepEqual(deviceFeatures({ features: ['rpc'] }), { extensions: false, rpc: true });
  // firmware older than the rpc token still answers cmd
  assert.deepEqual(deviceFeatures({ features: ['extensions'] }), { extensions: true, rpc: true });
  assert.deepEqual(deviceFeatures({ features: [' RPC '] }), { extensions: false, rpc: true });
  assert.deepEqual(deviceFeatures({ features: ['applets'] }), { extensions: false, rpc: false });
  assert.deepEqual(deviceFeatures({}), { extensions: false, rpc: false });
  assert.deepEqual(deviceFeatures(undefined), { extensions: false, rpc: false });
  assert.deepEqual(deviceFeatures({ features: 'extensions' }), { extensions: false, rpc: false });
});

test('normalizeExtensionState maps legacy embed aliases', () => {
  assert.equal(normalizeExtensionState('enabled'), 'running');
  assert.equal(normalizeExtensionState('disabled'), 'stopped');
  assert.equal(normalizeExtensionState('running'), 'running');
  assert.equal(normalizeExtensionState('failed'), 'failed');
});

test('normalizeReportedApps reads both string and object shapes', () => {
  const embed = normalizeReportedApps({
    coap: { kind: 'builtin', role: 'core', state: 'enabled', ram: 10468, version: '1.0.0', canStart: true, canStop: false },
    thermo: { kind: 'script', state: 'disabled', ram: 0, version: '0.3.1' },
  });
  assert.deepEqual(embed[0], {
    name: 'coap', state: 'running', kind: 'builtin', role: 'core', version: '1.0.0',
    ram: 10468, canStart: true, canStop: false,
  });
  // A card that declares nothing declares no verbs either, so the console hides its buttons.
  assert.deepEqual(embed[1], {
    name: 'thermo', state: 'stopped', kind: 'script', role: undefined, version: '0.3.1',
    ram: 0, canStart: false, canStop: false,
  });
  const stm32 = normalizeReportedApps({ http: 'running', site: 'stopped' });
  assert.deepEqual(stm32.map((r) => [r.name, r.state, r.canStart, r.canStop]), [
    ['http', 'running', false, false],
    ['site', 'stopped', false, false],
  ]);
  assert.deepEqual(normalizeReportedApps(null), []);
  assert.deepEqual(normalizeReportedApps(['x']), []);
});

test('readLifecycleCaps reads only a literal true as a verb the device answers', () => {
  assert.deepEqual(readLifecycleCaps({}), { canStart: false, canStop: false });
  assert.deepEqual(readLifecycleCaps({ canStart: false, canStop: false }), { canStart: false, canStop: false });
  assert.deepEqual(readLifecycleCaps({ canStart: true }), { canStart: true, canStop: false });
  assert.deepEqual(readLifecycleCaps({ canStart: 'true', canStop: 1 }), { canStart: false, canStop: false });
});

test('isCoreExtension guards the session card by role, not by its name', () => {
  assert.equal(isCoreExtension('core'), true);
  assert.equal(isCoreExtension('normal'), false);
  assert.equal(isCoreExtension(undefined), false);
});

test('transportState exposes active transport and filters available list', () => {
  assert.deepEqual(transportState({ transport: { active: 'mqtt', available: ['coap', 'mqtt', 7] } }), { active: 'mqtt', available: ['coap', 'mqtt'] });
  assert.deepEqual(transportState({}), { available: [] });
});

test('configSetRequest uses extension/config-set for embed and extension-config for stm32', () => {
  assert.deepEqual(configSetRequest('embed', 'thermo', { periodS: 120 }), {
    method: 'extension',
    params: { action: 'config-set', name: 'thermo', config: { periodS: 120 } },
  });
  assert.deepEqual(configSetRequest('stm32', 'iot', { logLevel: 'warn' }, true), {
    method: 'extension-config',
    params: { name: 'iot', action: 'set', config: { logLevel: 'warn' }, autostart: true },
  });
});

test('configFits enforces the 2 KB embed config limit', () => {
  assert.equal(EMBED_CONFIG_MAX_BYTES, 2048);
  assert.equal(configFits({ a: 1 }), true);
  assert.equal(configFits({ big: 'x'.repeat(2100) }), false);
});

test('configFits honours an explicit STM32 limit of 127 bytes', () => {
  assert.equal(STM32_CONFIG_MAX_BYTES, 127);
  assert.equal(configFits({ a: 1 }, STM32_CONFIG_MAX_BYTES), true);
  assert.equal(configFits({ big: 'x'.repeat(130) }, STM32_CONFIG_MAX_BYTES), false);
});

test('stm32ConfigSupported requires a config object in the extension-config reply', () => {
  assert.equal(stm32ConfigSupported({ name: 'iot', autostart: true, config: {} }), true);
  assert.equal(stm32ConfigSupported({ autostart: { iot: true } }), false);
  assert.equal(stm32ConfigSupported(undefined), false);
  assert.equal(stm32ConfigSupported(null), false);
  assert.equal(stm32ConfigSupported(['config']), false);
});

test('extensionPropertiesToFormFields maps embed types and hides unknown', () => {
  const fields = extensionPropertiesToFormFields([
    {
      key: 'strips',
      type: 'array',
      label: 'Strips',
      max: 4,
      add: { gpio: 16, length: 8 },
      add_label: 'Add strip',
      fields: [
        { key: 'gpio', type: 'number', label: 'GPIO', min: 0 },
        { key: 'length', type: 'number', label: 'LEDs', min: 1, max: 256 },
      ],
    },
    { key: 'mode', type: 'enum', label: 'Mode', values: ['effect', 'auto'], default: 'effect' },
    { key: 'tz', type: 'timezone', label: 'Timezone', placeholder: 'empty = local' },
    {
      key: 'quiet',
      type: 'object',
      label: 'Quiet hours',
      fields: [
        { key: 'enabled', type: 'boolean', label: 'Enabled', default: false },
        { key: 'from', type: 'time', label: 'From', default: '23:00' },
      ],
    },
    { key: 'blob', type: 'wasm', label: 'Nope' },
  ]);
  assert.equal(fields.length, 4);
  assert.equal(fields[0].type, 'array');
  assert.equal(fields[0].wide, true);
  assert.equal(fields[0].fields?.[0].type, 'number');
  assert.equal(fields[1].type, 'select');
  assert.deepEqual(fields[1].options, [
    { value: 'effect', label: 'effect' },
    { value: 'auto', label: 'auto' },
  ]);
  assert.equal(fields[2].type, 'timezone');
  assert.equal(fields[3].type, 'object');
  assert.equal(fields[3].fields?.[0].type, 'checkbox');
  assert.equal(fields[3].fields?.[1].type, 'time');
});

test('initialExtensionConfig seeds nested defaults without String(object)', () => {
  const cfg = initialExtensionConfig(
    [
      { key: 'strips', type: 'array', add: { gpio: 16 } },
      {
        key: 'quiet',
        type: 'object',
        fields: [
          { key: 'enabled', type: 'boolean', default: false },
          { key: 'from', type: 'time', default: '23:00' },
        ],
      },
      { key: 'mode', type: 'enum', default: 'auto' },
    ],
    { mode: 'effect' },
  );
  assert.deepEqual(cfg.strips, []);
  assert.deepEqual(cfg.quiet, { enabled: false, from: '23:00' });
  assert.equal(cfg.mode, 'effect');
});

test('findSourceEditorPanel detects ui.editor and lang=lua', () => {
  assert.equal(findSourceEditorPanel(undefined), null);
  assert.equal(findSourceEditorPanel({ title: 'led' }), null);
  assert.deepEqual(findSourceEditorPanel({ lang: 'lua' }), { title: 'main.lua', lang: 'lua' });
  const panel = findSourceEditorPanel({
    lang: 'lua',
    ui: {
      layout: 'stack',
      panels: [
        { id: 'form', type: 'form', title: 'Config' },
        {
          id: 'src',
          type: 'editor',
          title: 'main.lua',
          bind: { lang: 'lua', get: 'source-get', put: 'source-set' },
        },
      ],
    },
  });
  assert.deepEqual(panel, { id: 'src', title: 'main.lua', lang: 'lua' });
  assert.ok(SOURCE_MAX_PUT_BYTES === 16384);
});

test('splitInstallChunks covers empty source payload', () => {
  assert.deepEqual(splitInstallChunks(new Uint8Array(0)), []);
});