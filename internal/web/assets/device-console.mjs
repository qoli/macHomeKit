import {describeDevice} from './device-model.mjs';

function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

// The same renderer serves every profile and composed service. Its only write
// dependency is the typed command interface, also used by the browser fixtures.
export function createDeviceConsole(container, {execute}) {
  const cards = new Map();
  const pending = new Set();
  let connected = false;

  function createCard(device) {
    const root = element('article', 'device');
    root.dataset.deviceId = device.id;
    const title = element('div', 'device-title');
    const icon = element('div', 'icon');
    icon.setAttribute('aria-hidden', 'true');
    const info = element('div');
    const name = element('h2');
    const subtitle = element('div', 'subtitle');
    info.append(name, subtitle);
    title.append(icon, info);
    const warning = element('p', 'device-warning');
    const controls = element('section', 'device-controls');
    controls.setAttribute('aria-label', '控制');
    const readings = element('section', 'device-readings');
    readings.setAttribute('aria-label', '狀態');
    const unavailable = element('details', 'unavailable');
    const unavailableSummary = element('summary');
    unavailable.append(unavailableSummary);
    const diagnostics = element('details', 'diagnostics');
    const diagnosticsSummary = element('summary', '', '狀態詳情');
    const diagnosticList = element('dl');
    diagnostics.append(diagnosticsSummary, diagnosticList);
    const receipt = element('p', 'receipt');
    receipt.setAttribute('role', 'status');
    root.append(title, warning, controls, readings, unavailable, diagnostics, receipt);
    return {root, name, icon, subtitle, warning, controls, readings, unavailable,
      unavailableSummary, diagnostics, diagnosticList, receipt, rows: new Map(), device};
  }

  async function command(card, capabilityID, value) {
    const capability = card.device.capabilities.find(item => item.id === capabilityID);
    const key = card.device.id + '/' + capabilityID;
    if (!connected || !capability?.can_write || pending.has(key)) return;
    pending.add(key);
    card.receipt.dataset.error = 'false';
    card.receipt.textContent = '正在傳送…';
    updateCard(card, card.device);
    try {
      await execute(card.device.id, {capability: capabilityID, value});
      card.receipt.textContent = capability.kind === 'action' || capability.kind === 'enum_action'
        ? '動作已獲接受。' : '指令已獲接受，等待設備回報。';
    } catch (error) {
      card.receipt.dataset.error = 'true';
      card.receipt.textContent = '操作失敗：' + (error?.message ?? String(error));
    } finally {
      pending.delete(key);
      if (cards.get(card.device.id) === card) updateCard(card, card.device);
    }
  }

  function createRow(card, model) {
    const root = element('div', 'row');
    root.dataset.capability = model.id;
    const head = element('div', 'row-head');
    const label = element('span', 'label');
    const value = element('span', 'value');
    head.append(label, value);
    root.append(head);
    const controls = element('div', 'controls');
    const inputs = [];
    const c = model.capability;
    if (c.writable && model.state !== 'unsupported') {
      root.append(controls);
      const button = (text, target, toggle = false) => {
        const input = element('button', '', text);
        input.type = 'button';
        input.setAttribute('aria-label', card.device.name + ' ' + model.label + ' ' + text);
        if (toggle) input.setAttribute('role', 'switch');
        input.addEventListener('click', () => command(card, model.id, target));
        controls.append(input);
        inputs.push(input);
      };
      if (c.kind === 'boolean') {
        if (c.available) button(model.booleanLabels[c.value ? 1 : 0], !c.value, true);
        else { button(model.booleanLabels[0], true); button(model.booleanLabels[1], false); }
      } else if (c.kind === 'action') {
        button('執行', true);
      } else if (c.kind === 'number' || c.kind === 'enum' || c.kind === 'enum_action') {
        const select = c.kind === 'enum' || c.kind === 'enum_action';
        const input = element(select ? 'select' : 'input');
        input.setAttribute('aria-label', card.device.name + ' ' + model.label);
        if (select) {
          const placeholder = element('option', '', c.kind === 'enum_action' ? '選擇動作…' : '選擇設定…');
          placeholder.value = '';
          placeholder.disabled = true;
          input.append(placeholder);
          for (const option of model.options) {
            const node = element('option', '', option.label);
            node.value = option.value;
            input.append(node);
          }
        } else {
          input.type = model.inputType;
          for (const field of ['min', 'max', 'step']) if (c[field] !== undefined) input[field] = c[field];
          if (c.step === undefined) input.step = 'any';
        }
        input.addEventListener('change', () => {
          if (!select && !input.checkValidity()) { input.reportValidity(); return; }
          if (input.value === '') return;
          command(card, model.id, select ? input.value : Number(input.value));
        });
        controls.append(input);
        inputs.push(input);
      }
    }
    return {root, label, value, inputs, contract: rowContract(model)};
  }

  function rowContract(model) {
    const c = model.capability;
    return JSON.stringify([model.label, c.kind, c.writable, c.min, c.max, c.step, model.options, model.booleanLabels,
      model.inputType, c.kind === 'boolean' ? [c.available, c.value] : null]);
  }

  function updateCard(card, device) {
    card.device = device;
    const model = describeDevice(device);
    card.name.textContent = model.name;
    card.icon.textContent = model.icon;
    card.subtitle.textContent = model.type + ' · ' + (device.homekit.mode === 'none' ? '網頁控制' : 'HomeKit 配件');
    card.warning.textContent = model.warning;
    card.warning.hidden = !model.warning;
    const positions = {controls: 0, readings: 0, unavailable: 1};
    for (const descriptor of model.rows) {
      let row = card.rows.get(descriptor.id);
      if (row && row.contract !== rowContract(descriptor)) {
        row.root.remove(); card.rows.delete(descriptor.id); row = undefined;
      }
      if (!row) { row = createRow(card, descriptor); card.rows.set(descriptor.id, row); }
      row.root.dataset.state = descriptor.state;
      row.label.textContent = descriptor.label;
      row.value.textContent = descriptor.value + (descriptor.state === 'inferred' ? '（推導）' : '');
      for (const input of row.inputs) {
        input.setAttribute('aria-label', device.name + ' ' + descriptor.label);
        input.disabled = !connected || !descriptor.canWrite || pending.has(device.id + '/' + descriptor.id);
        if (input.getAttribute('role') === 'switch') input.setAttribute('aria-checked', String(descriptor.capability.value));
        else if (input.tagName !== 'BUTTON' && document.activeElement !== input) {
          const c = descriptor.capability;
          input.value = c.available && c.kind !== 'enum_action' ? String(c.value) : '';
          if (input.tagName === 'SELECT' && input.selectedIndex === -1) input.value = '';
        }
      }
      const parent = card[descriptor.section];
      const next = parent.children[positions[descriptor.section]++];
      if (next !== row.root) parent.insertBefore(row.root, next ?? null);
    }
    for (const [id, row] of card.rows) {
      if (!model.rows.some(item => item.id === id)) { row.root.remove(); card.rows.delete(id); }
    }
    card.controls.hidden = !model.rows.some(row => row.section === 'controls');
    card.readings.hidden = !model.rows.some(row => row.section === 'readings');
    const unavailableCount = model.rows.filter(row => row.section === 'unavailable').length;
    card.unavailable.hidden = unavailableCount === 0;
    card.unavailableSummary.textContent = model.unavailableSummary;
    card.diagnostics.hidden = model.diagnostics.length === 0;
    card.diagnosticList.replaceChildren();
    for (const diagnostic of model.diagnostics) {
      card.diagnosticList.append(element('dt', '', diagnostic.label), element('dd', '', diagnostic.message));
    }
  }

  return {
    render(devices) {
      container.querySelector('.empty')?.remove();
      for (const [index, device] of devices.entries()) {
        let card = cards.get(device.id);
        if (!card) { card = createCard(device); cards.set(device.id, card); }
        updateCard(card, device);
        const next = container.children[index];
        if (next !== card.root) container.insertBefore(card.root, next ?? null);
      }
      for (const [id, card] of cards) {
        if (!devices.some(device => device.id === id)) { card.root.remove(); cards.delete(id); }
      }
      if (!devices.length) container.append(element('div', 'empty', '尚未配置裝置。'));
    },
    setConnected(value) {
      connected = value;
      for (const card of cards.values()) updateCard(card, card.device);
    },
  };
}
