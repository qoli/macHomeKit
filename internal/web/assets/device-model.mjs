// Device JSON is resolved by the shared Device Protocol. This module consumes
// that contract, never HA entity names or a separate list of expected controls.
const kinds = new Set(['boolean', 'number', 'enum', 'action', 'enum_action', 'event']);
const types = {
  'air_purifier.v1': ['空氣清淨機', '◍'],
  'fan.v1': ['風扇', '❋'], 'climate.v1': ['空調', '❄'],
  'television.v1': ['電視', '▣'], 'switch.v1': ['開關', '⏻'],
  light: ['燈光', '☼'], outlet: ['插座', '⏻'], switch: ['開關', '⏻'],
  motion: ['人體感應', '◉'], temperature: ['感測器', '◌'],
  humidity: ['感測器', '◌'], stateless_switch: ['實體按鍵', '⌘'],
};

function valueLabel(capability, value) {
  return capability.value_labels && Object.hasOwn(capability.value_labels, String(value))
    ? capability.value_labels[String(value)] : undefined;
}

function displayValue(capability, state) {
  if (state === 'unsupported') return '不支援此功能型別';
  if (state === 'waiting') return '尚未觸發';
  if (capability.kind === 'action' || capability.kind === 'enum_action') {
    return capability.can_write ? '單次動作' : '目前不可操作';
  }
  if (!capability.available) return '暫無讀值';
  if (capability.kind === 'event') {
    const date = new Date(capability.value);
    return Number.isNaN(date.getTime()) ? '事件時間無效' : date.toLocaleString('zh-Hant');
  }
  if (capability.kind === 'boolean') {
    return valueLabel(capability, capability.value)
      ?? (capability.writable ? (capability.value ? '開啟' : '關閉') : (capability.value ? '是' : '否'));
  }
  if (capability.kind === 'enum') {
    const label = valueLabel(capability, capability.value) ?? capability.value;
    return capability.options.includes(capability.value) ? label : `${label}（目前值未列入選項）`;
  }
  if (!Number.isFinite(capability.value)) return '讀值格式無效';
  const number = Number.isInteger(capability.value) ? capability.value : Number(capability.value.toFixed(1));
  return `${number}${capability.unit ? ' ' + capability.unit : ''}`;
}

export function describeDevice(device) {
  const [type, icon] = types[device.profile] ?? types[device.services?.[0]?.type] ?? ['裝置', '◌'];
  const rows = device.capabilities.map(capability => {
    const state = !kinds.has(capability.kind) ? 'unsupported'
      : capability.error_code === 'awaiting_event' ? 'waiting'
      : !capability.available ? 'unavailable'
      : capability.inferred ? 'inferred' : 'observed';
    const action = capability.kind === 'action' || capability.kind === 'enum_action';
    const canWrite = Boolean(capability.writable && capability.can_write && state !== 'unsupported'
      && (capability.kind !== 'number' || capability.available));
    return {
      id: capability.id, label: capability.label, kind: capability.kind, state, canWrite,
      value: displayValue(capability, state), capability,
      options: (capability.options ?? []).map(value => ({value, label: valueLabel(capability, value) ?? value})),
      booleanLabels: [valueLabel(capability, true) ?? '開啟', valueLabel(capability, false) ?? '關閉'],
      // Unknown numeric readings never become the range input's implicit zero.
      inputType: capability.kind === 'number' && capability.unit === '%' && capability.available
        && capability.min !== undefined && capability.max !== undefined ? 'range' : 'number',
      section: (state === 'unavailable' && !canWrite) || (action && !canWrite) || state === 'unsupported'
        ? 'unavailable' : capability.writable ? 'controls' : 'readings',
    };
  });
  const unavailable = rows.filter(row => row.section === 'unavailable');
  const unavailableSummary = `${unavailable.length} 項功能` + (unavailable.some(row =>
    row.kind === 'action' || row.kind === 'enum_action') ? '目前不可操作' : '暫無讀值');
  const inferred = rows.some(row => row.state === 'inferred');
  return {
    id: device.id, name: device.name, type, icon, rows,
    unavailableSummary,
    warning: unavailable.length ? unavailableSummary
      : inferred ? '目前使用推導狀態，尚未取得新回報' : '',
    diagnostics: rows.flatMap(row => row.capability.error
      ? [{label: row.label, message: row.capability.error}]
      : row.state === 'unsupported' ? [{label: row.label, message: `Unsupported capability kind: ${row.kind}`}]
      : []),
  };
}
