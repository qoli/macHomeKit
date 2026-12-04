import {createDeviceConsole} from './device-console.mjs';

const $ = selector => document.querySelector(selector);
let stream;
let homekit = {};
let names = new Map();

async function execute(deviceID, command) {
  const response = await fetch('/api/v1/devices/' + encodeURIComponent(deviceID) + '/commands', {
    method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(command),
  });
  const data = await response.json();
  if (!response.ok) throw data.error ?? new Error(response.statusText);
  return data;
}

const consoleView = createDeviceConsole($('#devices'), {execute});

function renderPairing() {
  const root = $('#pin');
  root.replaceChildren();
  const add = (name, status) => {
    const row = document.createElement('div');
    row.textContent = name + '：' + (status.pin ?? '暫無配對碼') + ' · '
      + (status.paired ? '已配對' : status.running ? '可配對' : '未運行');
    root.append(row);
  };
  add('macHomeKit 橋接器', homekit);
  for (const accessory of homekit.accessories ?? []) add(names.get(accessory.device_id) ?? accessory.device_id, accessory);
  $('#pair-status').textContent = '獨立配件需分別加入 Apple 家庭；已配對的設備會保留原有身分。';
}

function connect() {
  stream?.close();
  consoleView.setConnected(false);
  $('#connection').textContent = '正在連線…';
  $('#connection').dataset.live = 'false';
  $('#reconnect').hidden = true;
  stream = new EventSource('/api/v1/events');
  stream.addEventListener('snapshot', event => {
    try {
      const payload = JSON.parse(event.data);
      homekit = payload.homekit;
      const devices = payload.devices ?? [];
      names = new Map(devices.map(device => [device.id, device.name]));
      consoleView.render(devices);
      consoleView.setConnected(true);
      const errors = [payload.configuration?.error, payload.error?.message, homekit.error,
        ...(homekit.accessories ?? []).filter(item => item.error)
          .map(item => `${names.get(item.device_id) ?? item.device_id}：${item.error}`)];
      $('#notice').textContent = [...new Set(errors.filter(Boolean))].join('\n');
      if (payload.error && !devices.length) $('#devices .empty').textContent = '裝置尚未就緒，請查看上方狀態。';
      $('#connection').textContent = '即時狀態已連線';
      $('#connection').dataset.live = 'true';
      if ($('#pairing').open) renderPairing();
    } catch (error) {
      consoleView.setConnected(false);
      stream.close();
      $('#notice').textContent = '無法顯示設備資料：' + (error?.message ?? String(error));
      $('#connection').textContent = '設備資料有誤';
      $('#connection').dataset.live = 'false';
      $('#reconnect').hidden = false;
    }
  });
  stream.onerror = () => {
    consoleView.setConnected(false);
    stream.close();
    $('#connection').textContent = '狀態連線中斷';
    $('#connection').dataset.live = 'false';
    $('#reconnect').hidden = false;
    $('#notice').textContent = '無法取得最新狀態。請重新連線後操作。';
  };
}

$('#reconnect').addEventListener('click', connect);
$('#pair').addEventListener('click', () => { renderPairing(); $('#pairing').showModal(); });
$('#close-pairing').addEventListener('click', () => $('#pairing').close());
window.addEventListener('pagehide', () => stream?.close());
window.addEventListener('pageshow', event => { if (event.persisted) connect(); });
connect();
