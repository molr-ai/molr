import { useCallback, useSyncExternalStore } from 'react';
export type RoutePage = 'plans' | 'assistants' | 'todos' | 'schedules' | 'resources' | 'settings' | 'workbench' | 'extensions' | 'account';
const pages: RoutePage[] = ['plans', 'assistants', 'todos', 'schedules', 'resources', 'settings', 'workbench', 'extensions', 'account'];
function readRoute(hash = location.hash) {
  const [path, query = ''] = hash.replace(/^#\/?/, '').split('?');
  const [raw, rawID = '', contribution = ''] = path.split('/');
  let entry = contribution;
  try { entry = decodeURIComponent(contribution); } catch { entry = ''; }
  const id = raw === 'extensions' ? `${rawID}${entry ? '/' + entry : ''}` : rawID;
  const requestedSandbox = new URLSearchParams(query).get('sandbox') ?? '';
  const sandboxID = raw === 'resources' && /^[A-Za-z0-9_-]{1,128}$/.test(requestedSandbox) ? requestedSandbox : '';
  const turn = new URLSearchParams(query).get('turn') ?? '';
  const turnID = raw === 'workbench' && /^[A-Za-z0-9_-]{1,128}$/.test(turn) ? turn : '';
  const event = new URLSearchParams(query).get('event') ?? '';
  const eventID = raw === 'workbench' && !turnID && /^[A-Za-z0-9_-]{1,128}$/.test(event) ? event : '';
  const message = new URLSearchParams(query).get('message') ?? '';
  const messageID = raw === 'assistants' && /^[A-Za-z0-9_-]{1,128}$/.test(message) ? message : '';
  const requestedPanel = new URLSearchParams(query).get('panel');
  const panel = raw === 'assistants' && ['info','permissions','channel','tasks'].includes(requestedPanel ?? '') ? requestedPanel as 'info'|'permissions'|'channel'|'tasks' : undefined;
  const requestedTask = new URLSearchParams(query).get('task') ?? '';
  const taskID = panel === 'tasks' && /^[A-Za-z0-9_-]{1,128}$/.test(requestedTask) ? requestedTask : '';
  const planID = raw === 'assistants' && panel === 'tasks' ? new URLSearchParams(query).get('plan') || '' : '';
  const planAt = ['plans','todos','schedules'].includes(raw) || panel === 'tasks' ? new URLSearchParams(query).get('at') || '' : '';
  const execution = new URLSearchParams(query).get('execution') || '';
  const planExecutionID = ['plans','todos','schedules'].includes(raw) || panel === 'tasks' ? execution : '';
  return { planID, planAt, planExecutionID, sandboxID, panel, taskID, page: raw === 'todos' || raw === 'schedules' ? 'plans' as const : pages.includes(raw as RoutePage) ? raw as RoutePage : 'assistants' as const, id: (raw === 'extensions' ? /^[a-z0-9.-]+\/(?:[a-z0-9_-]+|@settings|@admin)$/.test(id) : /^[A-Za-z0-9_-]{1,128}$/.test(id)) ? id : '', turnID, eventID, messageID };
}
export function guardedNavigation(action: () => void) {
  if (window.dispatchEvent(new CustomEvent('molr:before-navigation', { cancelable: true, detail: action }))) action();
}
function subscribeRoute(changed: () => void) {
  window.addEventListener('hashchange', changed);
  return () => window.removeEventListener('hashchange', changed);
}
const routeSnapshot = () => location.hash;
export function useNavigation() {
  // Recheck the URL when a suspended page subscribes: a rapid navigation may
  // have happened after render but before its effects were attached.
  const route = readRoute(useSyncExternalStore(subscribeRoute, routeSnapshot));
  const navigate = useCallback((page: RoutePage, id = '', turnID = '', messageID = '') => guardedNavigation(() => {
    if (page === 'todos' || page === 'schedules') page = 'plans';
    if (page !== 'workbench') turnID = '';
    if (page !== 'assistants') messageID = '';
    const query = new URLSearchParams();
    if (turnID) query.set('turn', turnID);
    if (messageID) query.set('message', messageID);
    location.hash = `/${page}${id ? `/${(page === 'extensions' ? id.split('/').map(encodeURIComponent).join('/') : encodeURIComponent(id))}` : ''}${query.size ? `?${query}` : ''}`;
  }), []);
  const navigateSandbox = useCallback((id = '', replace = false) => guardedNavigation(() => {
    const path = `/resources${id ? `?sandbox=${encodeURIComponent(id)}` : ''}`;
    if (replace) location.replace('#' + path);
    else location.hash = path;
  }), []);
  const closePanel = useCallback(() => {
    if (!readRoute().panel) return;
    const url = new URL(location.href), [path, search = ''] = url.hash.split('?');
    const query = new URLSearchParams(search);
    for (const key of ['panel','task','plan','at','execution']) query.delete(key);
    url.hash = path + (query.size ? `?${query}` : '');
    history.replaceState(history.state, '', url);
    window.dispatchEvent(new HashChangeEvent('hashchange'));
  }, []);
  return { ...route, navigate, navigateSandbox, closePanel };
}
