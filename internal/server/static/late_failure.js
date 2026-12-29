// late_failure.js — sends of the Planner page and of the question cards that
// the gateway took (202) and then could not run: the session did not start,
// the turn failed, the message was pushed out of the queue. The gateway names
// such a send by its send_id in a send_error to every tab; the tab that made
// it hears of it here. The composer's own sends are send_message.js's.
import { NZ_CONTRACT } from './contract.js';
import { wsm } from './ws_manager.js';

const watched = new Map();
// The watched sends that never fail stay until as many newer ones push them
// out: nothing says a turn went well.
const MAX_WATCHED = 64;

// randomSendID is a fresh send_id ('s' + 32 hex). getRandomValues, not
// randomUUID: the dashboard is also served over plain-HTTP LAN addresses,
// where randomUUID does not exist.
export function randomSendID() {
  const b = new Uint8Array(16);
  crypto.getRandomValues(b);
  return 's' + Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
}

// watchSend returns the send_id of a send about to leave. failed(why, unknown)
// runs once if it fails after being taken; unknown says only the answer of the
// node was lost, which may be running it. why has no full stop, as more may
// be said after it.
export function watchSend(failed) {
  const id = randomSendID();
  watched.set(id, failed);
  if (watched.size > MAX_WATCHED) watched.delete(watched.keys().next().value);
  return id;
}

// unwatchSend forgets a send refused at once, which its caller deals with.
export const unwatchSend = (id) => watched.delete(id);

wsm.on(NZ_CONTRACT.WS.send_error, (msg) => {
  const failed = watched.get(msg.send_id);
  watched.delete(msg.send_id);
  failed((msg.error || '').replace(/。$/, ''), msg.status === 'unknown');
}, (msg) => watched.has(msg.send_id));
