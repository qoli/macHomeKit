import test from 'node:test';
import assert from 'node:assert/strict';
import {describeDevice} from './assets/device-model.mjs';

function device(capabilities, fields = {}) {
  return {id: 'physical-device', name: 'Fixture', profile: 'accessory.v1',
    homekit: {mode: 'bridge'}, capabilities, ...fields};
}
const power = {id: 'arbitrary-relay.power', label: '電源', kind: 'boolean',
  writable: true, available: true, can_write: true, value: false};

test('climate dry mode and target humidity render from the shared capabilities', () => {
  const view = describeDevice(device([
    {id: 'mode', label: '模式', kind: 'enum', writable: true, can_write: true,
      available: true, value: 'dry', options: ['cool', 'dry', 'heat', 'off'],
      value_labels: {dry: '除濕'}},
    {id: 'target_humidity', label: '目標濕度', kind: 'number', unit: '%',
      writable: true, can_write: true, available: true, value: 55, min: 30, max: 80, step: 5},
  ], {profile: 'climate.v1'}));
  assert.equal(view.rows[0].value, '除濕');
  assert.deepEqual(view.rows[0].options[1], {value: 'dry', label: '除濕'});
  assert.equal(view.rows[1].value, '55 %');
  assert.equal(view.rows[1].inputType, 'range');
  assert.equal(view.warning, '');
});

test('exposes exactly the resolved declarations, including arbitrary service IDs', () => {
  const minimal = describeDevice(device([power]));
  assert.deepEqual(minimal.rows.map(row => row.id), [power.id]);
  assert.equal(minimal.rows[0].section, 'controls');
  const brightness = {id: 'user-selected-id.brightness', label: '亮度', kind: 'number',
    writable: true, available: true, can_write: true, value: 0, unit: '%', min: 0, max: 100, step: 5};
  const extended = describeDevice(device([power, brightness]));
  assert.deepEqual(extended.rows.map(row => row.id), [power.id, brightness.id]);
  assert.equal(extended.rows[1].value, '0 %');
  assert.equal(extended.rows[1].inputType, 'range');
  assert.equal(extended.rows[1].capability.step, 5);
  assert.deepEqual(describeDevice(device([power])).rows.map(row => row.id), [power.id]);
});

test('missing readings stay unavailable, with the original error available as a diagnostic', () => {
  const view = describeDevice(device([power, {id: 'lamp.brightness', label: '亮度', kind: 'number',
    writable: true, can_write: true, available: false, unit: '%', min: 0, max: 100,
    error: 'missing or non-numeric value'}]));
  assert.equal(view.rows[0].value, '關閉');
  assert.equal(view.rows[1].value, '暫無讀值');
  assert.equal(view.rows[1].section, 'unavailable');
  assert.equal(view.rows[1].inputType, 'number');
  assert.equal(view.rows[1].canWrite, false);
  assert.equal(view.warning, '1 項功能暫無讀值');
  assert.equal(view.diagnostics[0].message, 'missing or non-numeric value');
});

test('awaiting a physical button is distinct from an offline event source', () => {
  const event = {id: 'remote.single', label: '單按', kind: 'event', available: false,
    error_code: 'awaiting_event', error: '尚未接收到按鍵事件'};
  const waiting = describeDevice(device([event]));
  assert.equal(waiting.warning, '');
  assert.equal(waiting.rows[0].value, '尚未觸發');
  assert.equal(waiting.rows[0].section, 'readings');
  assert.equal(waiting.diagnostics[0].message, event.error);
  const offline = describeDevice(device([{...event, error_code: undefined, error: 'HA runtime is not ready'}]));
  assert.equal(offline.rows[0].section, 'unavailable');
  assert.equal(offline.warning, '1 項功能暫無讀值');
});

test('keeps the approved inferred value and exposes its source error separately', () => {
  const view = describeDevice(device([{...power, inferred: true, error: 'DNS lookup failed'}]));
  assert.equal(view.rows[0].value, '關閉');
  assert.equal(view.rows[0].state, 'inferred');
  assert.equal(view.rows[0].canWrite, true);
  assert.match(view.warning, /推導/);
  assert.equal(view.diagnostics[0].message, 'DNS lookup failed');
});

test('uses declared TV input names and preserves observations outside the command allowlist', () => {
  const source = {id: 'a-source-role', label: '來源', kind: 'enum', writable: true,
    available: true, can_write: true, options: ['HDMI 3'], value: 'Apple OTT', value_labels: {'HDMI 3': '電腦'}};
  const view = describeDevice(device([source]));
  assert.deepEqual(view.rows[0].options, [{value: 'HDMI 3', label: '電腦'}]);
  assert.equal(view.rows[0].value, 'Apple OTT（目前值未列入選項）');
  assert.equal(view.rows[0].canWrite, true);
});

test('boolean meanings come from the declared typed capability, not ID guesses', () => {
  const view = describeDevice(device([{...power, id: 'custom-name', writable: false,
    value_labels: {'true': '偵測到移動', 'false': '未偵測到移動'}}]));
  assert.equal(view.rows[0].value, '未偵測到移動');
});

test('an unavailable action is not presented as a missing sensor reading', () => {
  const view = describeDevice(device([{id: 'one-shot', label: '關閉電視', kind: 'action',
    writable: true, available: true, can_write: false}]));
  assert.equal(view.rows[0].section, 'unavailable');
  assert.equal(view.rows[0].value, '目前不可操作');
  assert.equal(view.unavailableSummary, '1 項功能目前不可操作');
});

test('does not guess an input widget for a capability kind the console cannot handle', () => {
  const view = describeDevice(device([{id: 'future-kind', label: 'Future', kind: 'future',
    writable: true, available: true, can_write: true, value: 'opaque'}]));
  assert.equal(view.rows[0].canWrite, false);
  assert.equal(view.rows[0].section, 'unavailable');
  assert.match(view.diagnostics[0].message, /future/);
});
