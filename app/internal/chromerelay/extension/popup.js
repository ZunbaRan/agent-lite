'use strict';

const $ = (id) => document.getElementById(id);

function show(status) {
  const failed = !!status?.error;
  $('message').textContent = failed ? status.error : '';
  $('message').classList.toggle('error', failed);
  if (failed) return;
  $('pair').hidden = status.paired;
  $('forget').hidden = !status.paired;
  $('state').textContent = !status.paired
    ? 'Start pairing in Agent Lite, then enter the port and code it shows.'
    : status.connected
      ? 'Connected to Agent Lite.'
      : `Paired. Waiting for Agent Lite on port ${status.port}…`;
}

async function ask(popup, extra = {}) {
  show(await chrome.runtime.sendMessage({ popup, ...extra }));
}

$('id').textContent = chrome.runtime.id;

$('pair').addEventListener('submit', async (event) => {
  event.preventDefault();
  $('submit').disabled = true;
  try {
    await ask('pair', { port: $('port').value.trim(), code: $('code').value.trim() });
  } finally {
    $('submit').disabled = false;
    $('code').value = '';
  }
});

$('forget').addEventListener('click', () => ask('forget'));

ask('status');
setInterval(() => {
  // Leave the form and its error alone while the user types.
  if ($('pair').hidden) ask('status');
}, 1000);
