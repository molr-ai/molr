import { HostPrograms } from './HostPrograms';
import { useMutation } from '../../../use-mutation';
import { sandboxComputeState, usesNetworkToggle } from '../../../sandbox-types';
import { useErrorToast } from '../../../error-toasts';
import { gpuName } from '../../../gpu';
import { fullAccessHelp } from '../../../full-access';
import { fullAccessLabel, sandboxPermissions } from './PermissionTargetFields';
import type { SandboxPermission } from './PermissionTargetFields';
import { useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { ModalPresence, Drawer, Alert, Badge, Button, Progress, DropdownMenu, IconButton, Select, SlidingHighlight, Tabs, TextField, useBreakpoint } from '@molr/ui';
import type { MenuItem } from '@molr/ui';
import { ChevronRight, Cpu, Ellipsis, Globe, HardDrive, Pencil, Plus, RefreshCw, ShieldCheck, Unplug, Users, Trash2, Plug } from 'lucide-react';
import { SandboxSystemIcon } from './SandboxSystemIcon';
import type { Assistant, Grant, Resource } from '@molr/sdk';
import type { SandboxInfo, SandboxKind, SandboxResourceDetail, SandboxView } from '@molr/sdk';
export type { SandboxView } from '@molr/sdk';
import { api, APIError, onMutation } from '@molr/sdk';
import { useCopy, useQuery, useSession } from '../../../state';
import { sandboxResourceName, useSandboxCopy } from '../../../sandbox-copy';
import { useSandboxPreference } from '../../../sandbox-navigation';
import { useNavigation } from '../../../navigation';
import { sandboxReason } from '../../../sandbox';
import { SettingsHelp } from '../components/SettingsHelp';
import { ActionCancelled, Confirm, EditDialog, Empty, Loading, useAction } from '../components/common';
import { SandboxChooser } from './SandboxManagement';
import { SandboxMaintenance } from './SandboxMaintenance';
import { SandboxConnection, connectionError } from './SandboxConnection';
import { SandboxAccess, activeResourceGrants } from './SandboxAccess';

const kinds = sandboxPermissions;
const icons = { storage: HardDrive, compute: Cpu, network: Globe, full_access: ShieldCheck };
const isConnected = (sandbox: SandboxView) => sandbox.State === 'available';
function statusLabel(sandbox: SandboxView, copy: ReturnType<typeof useSandboxCopy>) {
  if(Object.hasOwn(copy.managementStates,sandbox.State))return copy.managementStates[sandbox.State as keyof typeof copy.managementStates];
  if (sandbox.State === 'disconnected') return copy.disconnected;
  if (sandbox.State === 'disabled' || (isConnected(sandbox) && !sandbox.Info.Enabled)) return copy.disabled;
  return isConnected(sandbox) ? sandbox.Local ? copy.ready : copy.connected : copy.offline;
}
export function Sandboxes({ resources, resourceID = '', connecting, onConnectingChange }: { resources: Resource[]; resourceID?: string; connecting: boolean; onConnectingChange: (open: boolean) => void }) {
  const { t, locale } = useCopy(), copy = useSandboxCopy(), query = useQuery<SandboxView[]>('/api/sandboxes'), check = useAction();
  const administrator=!!useSession().principal?.User?.Administrator;
  const [maintenance, setMaintenance] = useState<string>();
  const mobile = useBreakpoint('mobile'), compact = useBreakpoint('compact'), { sandboxID, navigateSandbox } = useNavigation();
  const listTrigger = useRef<HTMLButtonElement | null>(null);
  const [preferred, setPreferred] = useSandboxPreference<string>('sandbox', 'local', value => /^[A-Za-z0-9_-]{1,128}$/.test(value));
  const selected = sandboxID || preferred;
  const setSelected = (id: string) => { setPreferred(id); navigateSandbox(id); };
  const [kind, setKind] = useSandboxPreference<SandboxPermission>('kind', 'storage', value => kinds.includes(value as SandboxPermission));
  const details = useQuery<SandboxResourceDetail[]>(query.data?.some(item => item.ID === selected) ? `/api/sandboxes/${selected}/resources` : null);
  const grants = useQuery<Grant[]>('/api/grants', true), assistants = useQuery<Assistant[]>('/api/assistants', true);
  useEffect(() => onMutation(path => {
    if (path === '/api/sandboxes/delete') { query.reload(); return; }
    if (path.startsWith('/api/sandboxes/') || path.startsWith('/api/resources/') || path.startsWith('/api/grants')) { query.reload(); details.reload(); }
  }), [query.reload, details.reload]);
  const [editing, setEditing] = useState<SandboxView | null>(null), [disconnecting, setDisconnecting] = useState<SandboxView | null>(null), [renamingSandbox, setRenamingSandbox] = useState<SandboxView | null>(null), [adding, setAdding] = useState(false);
  const [deletingSandbox, setDeletingSandbox] = useState<SandboxView | null>(null);
  const [removing, setRemoving] = useState<Resource | null>(null), [renaming, setRenaming] = useState<Resource | null>(null), [access, setAccess] = useState<Resource | null>(null);
  const [showDisconnected, setShowDisconnected] = useState(false);
  const [reconnecting, setReconnecting] = useState<Resource | null>(null), [deleting, setDeleting] = useState<Resource | null>(null);
  useEffect(() => { setShowDisconnected(false); }, [selected, kind]);
  const target = resources.find(resource => resource.ID === resourceID);
  useEffect(() => { if (target && kinds.includes(target.Kind as SandboxKind)) { setPreferred(target.SandboxID || 'local'); setKind(target.Kind as SandboxKind); } }, [target?.ID, target?.SandboxID, target?.Kind]);
  useEffect(() => { if (query.data?.length && !query.data.some(item => item.ID === selected)) setPreferred(query.data[0].ID); }, [query.data, selected]);
  const sandbox = query.data?.find(item => item.ID === selected);
  const detailVisible = !!sandbox && (!mobile || !!sandboxID || !!target && kinds.includes(target.Kind as SandboxKind));
  useEffect(() => {
    if (mobile && !detailVisible) listTrigger.current?.focus({ preventScroll: true });
  }, [mobile, detailVisible, selected]);
  const workspace = resources.find(resource => (resource.SandboxID || 'local') === selected && resource.Provider === 'managed-workspace');
  const rows = resources.filter(resource => (resource.SandboxID || 'local') === selected && resource.Kind === kind && resource.Provider !== 'managed-workspace' && resource.State !== 'disconnected');
  const disconnectedRows = resources.filter(resource => (resource.SandboxID || 'local') === selected && resource.Kind === kind && resource.Provider !== 'managed-workspace' && resource.State === 'disconnected');
  const connected = !!sandbox && isConnected(sandbox), enabled = connected && sandbox.Info.Enabled;
  const computeState = sandbox ? sandboxComputeState(sandbox.Info, sandbox.State) : 'offline';
  const computeReady = computeState === 'ready';
  const inactive = sandbox && !enabled ? {
    title: statusLabel(sandbox, copy),
    description: sandbox.State === 'offline' ? copy.offlineHelp : connected || sandbox.State === 'disabled' ? copy.disabledHelp : '',
  } : null;
  const canShowAccess = enabled && (kind === 'full_access' ? sandbox.Info.Capabilities.FullAccess : kind !== 'compute' || computeReady);
  const accessResource = canShowAccess && access ? resources.find(item => item.ID === access.ID && (item.SandboxID || 'local') === selected && item.State === access.State) : undefined;
  useEffect(() => { if (!accessResource) setAccess(null); }, [accessResource]);
  useEffect(() => { if (!enabled) setShowDisconnected(false); }, [enabled]);
  const liveGrants = activeResourceGrants(grants.data ?? [], assistants.data ?? []);
  const grantDataReady = !!grants.data && !!assistants.data;
  const sources = sandbox ? sourceOptions(sandbox, kind === 'full_access' ? 'compute' : kind, copy) : [];
  const addLabel = kind === 'storage' ? copy.addDirectory : kind === 'network' ? copy.addNetwork : copy.enableCompute;
  const canAdd = kind !== 'full_access' && enabled && sources.length > 0 && (kind !== 'compute' || !rows.some(row => row.State !== 'disconnected'));
  const name = (item: SandboxView) => item.Local ? copy.local : item.Name;
  const refresh = () => void check.run(async () => { await api.post('/api/resources/check-sandbox', { ID: selected }); query.reload(); details.reload(); }, undefined, false);
  useErrorToast(query.error || details.error || grants.error || assistants.error || check.error, refresh);
  const menu: MenuItem[] = sandbox && !sandbox.Local ? [
    { id: 'rename', label: copy.rename, icon: <Pencil size={15} />, onSelect: () => setRenamingSandbox(sandbox) },
    ...(administrator?[{ id: 'maintenance', label: locale==='zh'?'服务端维护':'Server maintenance', icon: <RefreshCw size={15} />, onSelect: () => setMaintenance(sandbox.ID) }]:[]),
    ...(!sandbox.Method || sandbox.Method==='https' ? [{ id: 'credentials', label: copy.credentials, icon: <ShieldCheck size={15} />, onSelect: () => setEditing(sandbox) }] : []),
    ...(sandbox.State !== 'disconnected' ? [{ id: 'disconnect', label: copy.disconnect, icon: <Unplug size={15} />, danger: true, separatorBefore: true, onSelect: () => setDisconnecting(sandbox) }] : []),
    ...(administrator && sandbox.State === 'disconnected' && !sandbox.Maintenance ? [{ id: 'delete', label: copy.deleteSandbox, icon: <Trash2 size={15} />, danger: true, separatorBefore: true, onSelect: () => setDeletingSandbox(sandbox) }] : []),
  ] : [];
  const deleteSandbox = useMutation([deletingSandbox]);
  const disconnectResource = useMutation([removing]);
  const disconnectSandbox = useMutation([disconnecting]);
  const reconnectResource = useMutation([reconnecting]), deleteResource = useMutation([deleting]);
  const renderEmptyResources = () => {
    if (kind === 'compute' && !computeReady) return null;
    if (!sources.length && kind === 'storage') return sandboxEmpty(copy.directoriesNeeded, copy.directoriesHelp);
    if (!sources.length && kind === 'network') return sandboxEmpty(copy.networksNeeded, copy.networksHelp);
    if (kind === 'storage') return sandboxEmpty(copy.noDirectories, copy.noDirectoriesHelp);
    if (kind === 'network') return sandboxEmpty(copy.noNetworks, copy.noNetworksHelp);
    return sandboxEmpty(copy.noCompute, copy.noComputeHelp);
  };
  const renderResource = (resource: Resource) => {
    if (!sandbox) return null;
    const detail = details.data?.find(item => item.ID === resource.ID), count = new Set(liveGrants.filter(grant => grant.ResourceID === resource.ID && !grant.Scope.FullAccess).map(grant => grant.AssistantID)).size;
    const usable = enabled && resource.State === 'available' && (kind !== 'compute' || computeReady);
    const disconnected = resource.State === 'disconnected';
    const resourceMenu: MenuItem[] = [{ id: 'rename', label: copy.rename, icon: <Pencil size={15} />, onSelect: () => setRenaming(resource) }, ...(resource.State !== 'disconnected' && resource.Provider !== 'managed-workspace' ? [{ id: 'disconnect', label: t.resources.disconnect, icon: <Unplug size={15} />, danger: true, separatorBefore: true, onSelect: () => setRemoving(resource) }] : []), ...(disconnected ? [{ id: 'delete', label: copy.deleteResource, icon: <Trash2 size={15} />, danger: true, separatorBefore: true, disabled: !detail || detail.HasActiveGrants, disabledReason: detail?.HasActiveGrants ? copy.deleteBlocked : undefined, onSelect: () => setDeleting(resource) }] : [])];
    return <article className="sandbox-resource" key={resource.ID} data-resource-id={resource.ID}>
      <div className="sandbox-resource-body"><div className="sandbox-resource-heading"><h3>{sandboxResourceName(resource, copy)}</h3><Badge dot={false} tone={resource.State === 'disconnected' ? 'neutral' : kind === 'storage' ? 'neutral' : usable ? 'positive' : 'neutral'}>{resource.State === 'disconnected' ? copy.disconnected : !usable ? copy.unavailableShort : kind === 'storage' ? resource.Actions.includes('write') ? copy.readWrite : copy.readOnly : usable ? copy.available : copy.unavailableShort}</Badge></div>
      {resource.State === 'offline' && <p className="muted">{(t.errorReasons as Record<string, string>)[resource.Reason ?? ''] ?? sandboxReason(t, resource.Reason)}</p>}
      <ResourceDetails sandbox={sandbox} resource={resource} detail={detail} loading={details.loading && !details.data} /></div>
      <div className="sandbox-resource-footer">{disconnected && <Button size="sm" variant="secondary" onClick={() => setReconnecting(resource)} disabled={!connected}><Plug size={15} />{copy.reconnectResource}</Button>}{(usable || (disconnected && canShowAccess)) && <Button size="sm" variant="ghost" onClick={() => setAccess(resource)} disabled={!grantDataReady}><Users size={15} />{disconnected ? copy.access : grantDataReady ? count ? `${copy.authorized} · ${count}` : copy.grant : t.loading}</Button>}<DropdownMenu label={t.more} align="end" trigger={<IconButton label={`${t.more} · ${sandboxResourceName(resource, copy)}`}><Ellipsis size={16} /></IconButton>} items={resourceMenu} />{usable && !count && grantDataReady && <span className="muted">{copy.noAccess}</span>}</div>
    </article>;

  };
  if (query.loading && !query.data) return <div className="sandbox-workspace"><Loading /></div>;
  return <div className="sandbox-workspace">
    <div className="sandbox-layout">
      <aside className="sandbox-sidebar" hidden={mobile && detailVisible}>
        <SlidingHighlight as="ul" className="sandbox-list" value={selected} disabled={mobile} aria-label={copy.select}>{query.data?.map(item => <li key={item.ID}><button className="sandbox-item resource-sidebar-item" type="button" data-sliding-item={item.ID} aria-pressed={selected === item.ID} onClick={event => { listTrigger.current = event.currentTarget; setSelected(item.ID); }}>
          <SandboxSystemIcon os={item.Info.Capabilities.OS} /><span className="resource-sidebar-copy"><strong>{name(item)}</strong><small title={item.Endpoint}>{item.Local ? copy.builtin : item.Endpoint}</small><span className={`resource-sidebar-state ${isConnected(item) ? 'is-connected' : ''}`}>{statusLabel(item, copy)}</span></span>{mobile && <ChevronRight className="sandbox-item-caret" size={16} aria-hidden="true" />}
        </button></li>)}</SlidingHighlight>
        {!mobile && <Button className="sandbox-connect" variant="secondary" size="sm" onClick={() => onConnectingChange(true)}><Plus size={15} />{copy.connect}</Button>}
      </aside>
      {sandbox && <div className="sandbox-detail" hidden={!detailVisible}>
        <div className="sandbox-overview"><header className="sandbox-heading"><div className="sandbox-heading-copy"><div className="sandbox-title"><h2>{name(sandbox)}</h2><Badge tone={connected ? 'positive' : 'neutral'}>{statusLabel(sandbox, copy)}</Badge></div><p title={sandbox.Endpoint}>{sandbox.Local ? copy.builtin : sandbox.Endpoint}</p></div>
          <div className="sandbox-heading-actions"><SandboxRefreshButton key={sandbox.ID} label={copy.testAgain} busy={check.busy || query.loading} onClick={refresh} /><SettingsHelp label={copy.helpLabel} content={sandbox.Local ? copy.localHelp : copy.help} />{menu.length > 0 && <DropdownMenu label={t.more} align="end" trigger={<IconButton label={t.more}><Ellipsis size={18} /></IconButton>} items={menu} />}</div>
        </header>
        <div className="sandbox-overview-meta"><div className="sandbox-capabilities">
          <span data-ready={enabled && sandbox.Info.Storage}><HardDrive size={14} />{enabled && sandbox.Info.Storage ? copy.storageReady : copy.storageUnavailable}</span>
          <span data-ready={computeReady}><Cpu size={14} />{copy.computeStates[computeState]}</span>
          {enabled && sandbox.Info.Capabilities.FullAccess && <span><ShieldCheck size={14} />{copy.fullAccessAvailable}</span>}
        </div>{sandbox.CheckedAt && <p className="sandbox-checked">{copy.checkedAt} · {new Date(sandbox.CheckedAt).toLocaleTimeString(locale)} · {sandbox.Info.Capabilities.OS || 'Linux'}</p>}</div></div>
        {Object.hasOwn(copy.managementStates,sandbox.State) ? <Alert tone="neutral" title={statusLabel(sandbox,copy)}/> : !connected || !sandbox.Info.Enabled ? <Alert tone="warning" title={sandbox.State === 'disconnected' ? copy.disconnected : sandbox.State === 'disabled' ? copy.disabled : !connected ? copy.offline : copy.disabled}>{sandbox.State === 'disconnected' ? copy.reconnectHelp : sandbox.State === 'disabled' ? copy.disabledHelp : !connected ? connectionError(copy, sandbox.ConnectionReason) : copy.disabledHelp}{sandbox.State === 'offline' && <p>{copy.snapshot}</p>}</Alert> : null}
        <Tabs label={copy.title} value={kind} onValueChange={setKind} items={kinds.map(value => { const Icon = icons[value]; return { value, label: value === 'full_access' ? fullAccessLabel(locale === 'zh') : copy[value], icon: <Icon size={15} />, content: value === kind && (kind === 'full_access' ? <FullAccessSection inactive={inactive} sandbox={sandbox} resources={resources} grants={liveGrants} ready={grantDataReady} onAccess={setAccess} /> : <div className="sandbox-section">
          {kind === 'compute' && <ComputeSummary sandbox={sandbox} />}
          {kind === 'storage' && <StorageSummary sandbox={sandbox} resources={workspace ? [workspace, ...rows] : rows} details={details.data} loading={details.loading && !details.data} />}
          {kind === 'network' && <div className="sandbox-workspace-summary sandbox-network-summary"><Globe size={18} /><div><h3>{copy.networkOverview}</h3><p>{usesNetworkToggle(sandbox?.Info.Capabilities.NetworkBackend) ? (sandbox?.Info.Capabilities.NetworkBackend === 'appcontainer-toggle' ? copy.windowsNetworkHelp : copy.nativeNetworkHelp) : copy.networkQuotaHelp}</p></div><SettingsHelp label={copy.networkOverview} content={usesNetworkToggle(sandbox?.Info.Capabilities.NetworkBackend) ? (sandbox?.Info.Capabilities.NetworkBackend === 'appcontainer-toggle' ? copy.windowsNetworkHelp : copy.nativeNetworkHelp) : `${copy.automaticNetwork} ${copy.networkTransportHelp}`} /></div>}
          {kind === 'storage' && sandbox.Local && <div className="sandbox-workspace-summary sandbox-storage-summary sandbox-assistant-workspace" data-resource-id={workspace?.ID}>
            <HardDrive size={18} /><div><h3>{workspace ? sandboxResourceName(workspace, copy) : copy.workspace} <code>/work</code></h3><p>{copy.workspaceDescription}</p></div>
            <span className="sandbox-row-actions"><Badge dot={false}>{enabled && sandbox.Info.Storage ? copy.available : copy.unavailableShort}</Badge>{enabled && workspace && sandbox.Info.WorkspaceProjectQuotas && <Button size="sm" variant="ghost" disabled={!grantDataReady} onClick={() => setAccess(workspace)}>{copy.workspaceCapacity}</Button>}</span>
          </div>}
          <div className="sandbox-section-heading"><h3>{kind === 'storage' ? copy.directories : kind === 'network' ? copy.networkPolicy : copy.compute}</h3><div className="sandbox-row-actions">{enabled && disconnectedRows.length > 0 && <Button size="sm" variant="ghost" onClick={() => { details.reload(); setShowDisconnected(true); }}>{copy.disconnectedResources} · {disconnectedRows.length}</Button>}<SettingsHelp label={copy.sourceLabel} content={copy.limitsHelp} />{(canAdd || kind === 'storage') && <Button size="sm" variant="secondary" disabled={!canAdd} onClick={() => setAdding(true)}><Plus size={14} />{addLabel}</Button>}</div></div>
          {inactive ? sandboxEmpty(inactive.title, inactive.description) : rows.length ? <div className="sandbox-resources">{rows.map(renderResource)}</div> : renderEmptyResources()}
        </div>) }; })} />
      </div>}
    </div>
    <ModalPresence>{enabled && showDisconnected && <Drawer open side={compact ? 'bottom' : 'right'} title={copy.disconnectedResources} onOpenChange={open => { if (!open && !access && !renaming && !reconnecting && !deleting) setShowDisconnected(false); }}>
      <div className="sandbox-disconnected-resources">
      {disconnectedRows.length ? <div className="sandbox-resources">{disconnectedRows.map(renderResource)}</div> : <Empty title={copy.noDisconnected} />}</div>
    </Drawer>}</ModalPresence>
    <ModalPresence>{reconnecting && <Confirm title={copy.reconnectResource} description={copy.reconnectResourceHelp} onClose={() => setReconnecting(null)} onConfirm={() => reconnectResource('/api/resources/reconnect', { ID: reconnecting.ID }, reconnecting.Version)} />}</ModalPresence>
    <ModalPresence>{deleting && <Confirm danger title={copy.deleteResource} description={copy.deleteResourceHelp} onClose={() => setDeleting(null)} onConfirm={() => deleteResource('/api/resources/delete', { ID: deleting.ID }, deleting.Version)} />}</ModalPresence>
    <ModalPresence>{connecting && !administrator && <SandboxConnection onClose={()=>onConnectingChange(false)} onConnected={setSelected}/>}</ModalPresence>
    <ModalPresence>{connecting && administrator && <SandboxChooser onClose={() => onConnectingChange(false)} onConnected={(id,managed)=>{setSelected(id);query.reload();if(managed)setMaintenance(id)}} />}</ModalPresence>
    <ModalPresence>{maintenance && <SandboxMaintenance id={maintenance} onClose={()=>setMaintenance(undefined)} onChanged={()=>{query.reload();details.reload()}}/>}</ModalPresence>
    <ModalPresence>{editing && <SandboxConnection sandbox={editing} onClose={() => setEditing(null)} onConnected={setSelected} />}</ModalPresence>
    <ModalPresence>{adding && sandbox && kind !== 'full_access' && <AddSandboxResource sandbox={sandbox} kind={kind} onClose={() => setAdding(false)} onConnected={resource => { setAdding(false); setAccess(resource); }} />}</ModalPresence>
    <ModalPresence>{renamingSandbox && <RenameSandbox sandbox={renamingSandbox} onClose={() => setRenamingSandbox(null)} />}</ModalPresence>
    <ModalPresence>{deletingSandbox && <Confirm danger title={copy.deleteSandbox} description={`${deletingSandbox.Name} — ${copy.deleteSandboxHelp}`} onClose={() => setDeletingSandbox(null)} onConfirm={async () => {
      await deleteSandbox('/api/sandboxes/delete', { ID: deletingSandbox.ID }, deletingSandbox.Version);
      setPreferred('local');
      navigateSandbox('', true);
    }} />}</ModalPresence>
    <ModalPresence>{disconnecting && <Confirm danger title={copy.disconnect} description={copy.disconnectHelp} onClose={() => setDisconnecting(null)} onConfirm={() => disconnectSandbox('/api/sandboxes/disconnect', { ID: disconnecting.ID }, disconnecting.Version)} />}</ModalPresence>
    <ModalPresence>{removing && <Confirm danger title={t.resources.disconnect} description={t.resources.disconnectHelp} onClose={() => setRemoving(null)} onConfirm={() => disconnectResource('/api/resources/disconnect', { ID: removing.ID }, removing.Version)} />}</ModalPresence>
    <ModalPresence>{renaming && <RenameSandboxResource resource={renaming} onClose={() => setRenaming(null)} />}</ModalPresence>
    <ModalPresence>{accessResource && <SandboxAccess resources={resources} fullAccess={kind === 'full_access'} resource={accessResource} canGrant={accessResource.State === 'available'} onClose={() => setAccess(null)} />}</ModalPresence>
  </div>;
}
function SandboxRefreshButton({ label, busy, onClick }: { label: string; busy: boolean; onClick: () => void }) {
  const icon = useRef<SVGSVGElement | null>(null);
  const [spinning, setSpinning] = useState(false);
  useEffect(() => {
    const animation = icon.current?.getAnimations()[0];
    if (!animation?.effect) { setSpinning(false); return; }
    if (busy) {
      setSpinning(true);
      animation.effect.updateTiming({ iterations: Infinity });
      return;
    }
    // Stop at the next complete revolution, preserving the current angle and speed.
    const duration = Number(animation.effect.getTiming().duration);
    animation.effect.updateTiming({ iterations: Math.max(1, Math.ceil(Number(animation.currentTime) / duration)) });
    let cancelled = false;
    const finish = () => { if (!cancelled) setSpinning(false); };
    void animation.finished.then(finish, finish);
    return () => { cancelled = true; };
  }, [busy]);
  return <IconButton label={label} className="sandbox-refresh" disabled={busy} aria-busy={busy} data-spinning={busy || spinning} onClick={onClick}><RefreshCw ref={icon} size={17} /></IconButton>;
}
function sandboxEmpty(title: string, description: string) {
  return <div className="sandbox-empty"><Empty title={title} description={description} /></div>;
}
function FullAccessSection({ sandbox, resources, grants, ready, onAccess, inactive }: { inactive: { title: string; description: string } | null; sandbox: SandboxView; resources: Resource[]; grants: Grant[]; ready: boolean; onAccess: (resource: Resource) => void }) {
  const { t, locale } = useCopy(), copy = useSandboxCopy(), zh = locale === 'zh';
  const compute = resources.find(r => r.Kind === 'compute' && (r.SandboxID || 'local') === sandbox.ID && r.State === 'available');
  const available = !inactive && sandbox.Info.Capabilities.FullAccess;
  const count = new Set(grants.filter(g => g.ResourceID === compute?.ID && g.Scope.FullAccess).map(g => g.AssistantID)).size;
  return <div className="sandbox-section">
    <div className="sandbox-workspace-summary"><ShieldCheck size={18} /><div><h3>{fullAccessLabel(zh)}</h3><p>{fullAccessHelp(zh)}</p></div>{!inactive && <Badge dot={false} tone={available ? 'positive' : 'neutral'}>{available ? copy.available : copy.unavailableShort}</Badge>}</div>
    {inactive ? sandboxEmpty(inactive.title, inactive.description)
      : !available ? sandboxEmpty(copy.unavailableShort, zh ? '此沙盒尚未开放完全访问权限。' : 'Full access is not available on this sandbox.')
      : compute ? <article className="sandbox-resource" data-resource-id={compute.ID}>
      <div className="sandbox-resource-body"><div className="sandbox-resource-heading"><h3>{zh ? '完全访问权限' : 'Full access permission'}</h3></div>
      <p className="muted">{zh ? '独立授予，可设置有效期或随时撤销。存储、计算和网络权限仍可分别管理。' : 'Grant independently, set an expiry or revoke at any time. Storage, compute and network permissions remain separately managed.'}</p></div>
      <div className="sandbox-resource-footer"><Button size="sm" variant="ghost" disabled={!ready} onClick={() => onAccess(compute)}><Users size={15} />{ready ? count ? `${copy.authorized} · ${count}` : copy.grant : t.loading}</Button>{!count && ready && <span className="muted">{copy.noAccess}</span>}</div>
    </article> : sandboxEmpty(copy.noCompute, copy.noComputeHelp)}
    {available && <HostPrograms key={sandbox.ID} sandboxID={sandbox.ID} />}
  </div>;
}
function capacityLimit(machine: number | undefined, ceiling: number | undefined): number | undefined {
  const values = [machine, ceiling].filter((value): value is number => value !== undefined && value > 0);
  return values.length ? Math.min(...values) : undefined;
}
function capacityBytes(value: number | undefined, locale: string) {
  if (value === undefined || value < 0) return locale === 'zh' ? '未知' : 'Unknown';
  if (value === 0) return '0 B';
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  const unit = Math.min(Math.floor(Math.log(value) / Math.log(1024)), units.length - 1);
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: 1 }).format(value / 1024 ** unit)} ${units[unit]}`;
}
function UsageSnapshot({ label, value, detail }: { label: string; value: number | null | undefined; detail?: string }) {
  const { locale } = useCopy();
  if (value == null || !Number.isFinite(value) || value < 0 || value > 100) return <small className="sandbox-usage-unavailable muted">{locale === 'zh' ? '占用信息暂不可用' : 'Usage unavailable'}</small>;
  return <div title={detail}><Progress className="sandbox-usage" label={label} value={value} valueText={new Intl.NumberFormat(locale, { style: 'percent', maximumFractionDigits: 1 }).format(value / 100)} /></div>;
}
function StorageSummary({ sandbox, resources, details, loading }: { sandbox: SandboxView; resources: Resource[]; details?: SandboxResourceDetail[]; loading: boolean }) {
  const { t, locale } = useCopy(), zh = locale === 'zh', copy = useSandboxCopy();
  const directories = resources.filter(resource => resource.State !== 'disconnected');
  return <div className="sandbox-compute-summary"><div className="sandbox-section-heading"><h3>{zh ? '可使用的存储空间上限' : 'Available storage capacity'}</h3><span className="muted">{zh ? '由存储配额或磁盘容量决定' : 'Bounded by storage quotas or disk capacity'}</span></div>
    {loading ? <p className="muted">{t.loading}</p> : <dl className="sandbox-limits">{directories.length ? directories.map(resource => {
      const capacity = details?.find(detail => detail.ID === resource.ID)?.Capacity;
      const limit = capacityLimit(capacity?.StorageBytes, resource.Provider === 'managed-workspace' ? sandbox.Info.StorageCeilingBytes : undefined);
      return <div key={resource.ID}><dt>{sandboxResourceName(resource, copy)}</dt><dd>{capacityBytes(limit, locale)}</dd><UsageSnapshot label={zh ? '磁盘占用' : 'Disk usage'} value={capacity && capacity.StorageTotalBytes > 0 ? capacity.StorageUsedBytes / capacity.StorageTotalBytes * 100 : undefined} detail={capacity ? `${zh ? '磁盘剩余' : 'Disk free'} · ${capacity.StorageAvailableBytes === 0 ? '0 B' : capacityBytes(capacity.StorageAvailableBytes, locale)}` : undefined} /></div>;
    }) : <div><dt>{zh ? '连接目录后显示其容量' : 'Connect a directory to see its capacity'}</dt><dd>—</dd></div>}</dl>}
  </div>;
}
function ComputeSummary({ sandbox }: { sandbox: SandboxView }) {
  const { t, locale } = useCopy(), copy = useSandboxCopy(), caps = sandbox.Info.Capabilities, state = sandboxComputeState(sandbox.Info, sandbox.State), ready = state === 'ready';
  const host = sandbox.Info.HostCapacity, ceilings = sandbox.Info.AuthorizationCeilings;
  const cpu = capacityLimit(host?.CPUPercent, ceilings?.CPUPercent), memory = capacityLimit(host?.MemoryBytes, ceilings?.MemoryBytes), processes = capacityLimit(host?.Processes, ceilings?.Processes);
  const unknown = locale === 'zh' ? '未知' : 'Unknown';
  const gpus = [...(sandbox.Info.GPUs ?? []), ...(host?.GPUs ?? [])];
  const rows: [string, ReactNode][] = [
    [copy.cpu, cpu ? `${new Intl.NumberFormat(locale, { maximumFractionDigits: 2 }).format(cpu / 100)} ${locale === 'zh' ? '核' : 'cores'} · ${cpu}%` : unknown],
    [copy.memory, capacityBytes(memory, locale)], [copy.processes, processes ? new Intl.NumberFormat(locale).format(processes) : unknown],
    [copy.timeout, locale === 'zh' ? '由助理的计算授权决定' : 'Defined by the assistant’s compute grant'],
    ...(gpus.length ? [['GPU', <div className="sandbox-gpu-list">{gpus.map(g => <div className="sandbox-gpu" key={g.ID}><span>{gpuName(g.ID, gpus, locale)}{host?.GPUs?.includes(g) ? (locale === 'zh' ? '（随计算权限共享使用）' : ' (shared with compute permission)') : g.Available ? '' : locale === 'zh' ? '（不可用）' : ' (unavailable)'}</span><div className="sandbox-gpu-usage"><UsageSnapshot label={locale === 'zh' ? 'GPU 占用' : 'GPU usage'} value={g.UtilizationPercent} /><UsageSnapshot label={locale === 'zh' ? '显存占用' : 'GPU memory usage'} value={g.MemoryUsedBytes != null && g.MemoryBytes > 0 ? g.MemoryUsedBytes / g.MemoryBytes * 100 : undefined} detail={g.MemoryUsedBytes != null ? `${capacityBytes(g.MemoryUsedBytes, locale)} / ${capacityBytes(g.MemoryBytes, locale)}` : undefined} /></div></div>)}</div>] as [string, ReactNode]] : []),
  ];
  return <div className="sandbox-compute-summary">
    <div className="sandbox-section-heading"><h3>{locale === 'zh' ? '可申请的计算能力上限' : 'Requestable compute capacity'}</h3><span className="muted">{locale === 'zh' ? '由沙盒限制或机器容量决定' : 'Bounded by sandbox limits or machine capacity'}</span></div>
    <dl className="sandbox-limits">{rows.map(([label, value]) =>
      <div key={label} className={ready && (label === 'GPU' || label === copy.timeout) ? 'sandbox-limit-description' : undefined}>
        <dt>{label}</dt><dd>{ready ? value : unknown}</dd>
        {ready && label === copy.cpu && <UsageSnapshot label={locale === 'zh' ? '机器占用' : 'Machine usage'} value={host?.CPUUsagePercent} />}
        {ready && label === copy.memory && <UsageSnapshot label={locale === 'zh' ? '机器占用' : 'Machine usage'} value={host?.MemoryUsedBytes != null && host.MemoryBytes > 0 ? host.MemoryUsedBytes / host.MemoryBytes * 100 : undefined} detail={host?.MemoryUsedBytes != null ? `${capacityBytes(host.MemoryUsedBytes, locale)} / ${capacityBytes(host.MemoryBytes, locale)}` : undefined} />}
      </div>
    )}</dl>
    {ready && <div className="sandbox-isolation"><ShieldCheck size={16} /><span>{usesNetworkToggle(caps.NetworkBackend) ? (caps.NetworkBackend === 'appcontainer-toggle' ? copy.windowsIsolationReady : copy.nativeIsolationReady) : copy.isolationReady}</span><SettingsHelp label={copy.isolation} content={usesNetworkToggle(caps.NetworkBackend) ? (caps.NetworkBackend === 'appcontainer-toggle' ? copy.windowsIsolationHelp : copy.nativeIsolationHelp) : copy.isolationHelp} /></div>}
    {(state === 'disabled' || state === 'unavailable') && <>
      <h3>{copy.computeStates[state]}</h3>
      <p className="muted">{state === 'disabled' ? copy.computeDisabledHelp : copy.computeUnavailableHelp}</p>
      {state === 'unavailable' && <><p className="sandbox-isolation"><ShieldCheck size={16} /><span>{caps.Reason === 'available' ? copy.computeStates.unavailable : sandboxReason(t, caps.Reason)}</span></p>{caps.FullAccess && <p className="muted">{copy.computeFullAccessHelp}</p>}</>}
    </>}
  </div>;
}
function ResourceDetails({ sandbox, resource, detail, loading }: { sandbox: SandboxView; resource: Resource; detail?: SandboxResourceDetail; loading: boolean }) {
  const { t, locale } = useCopy(), copy = useSandboxCopy();
  if (loading) return <p className="muted">{t.loading}</p>;
  if (resource.Kind === 'compute') return <p className="muted sandbox-resource-description">{copy.computeResourceHelp}{sandbox.Info.Capabilities.GPUAccessMode === 'shared' && <><br/>{locale === 'zh' ? '包含系统允许访问的全部 GPU，共享使用。' : 'Includes shared use of all GPUs accessible under system permissions.'}</>}</p>;
  if (!detail) return <p className="muted">{copy.sourceMissing}</p>;
  if (resource.Provider === 'managed-workspace') return <p className="muted">{copy.workspaceDescription}</p>;
  if (resource.Kind === 'storage') {
    const source = sandbox.Info.Directories?.find(item => item.ID === detail.SourceID);
    return <div className="sandbox-directory-detail"><span className="muted">{copy.directorySource}</span><code className="sandbox-path">{detail.Path || source?.Name || detail.SourceID}</code>{!detail.Path && source && <small className="muted sandbox-path">{detail.SourceID}</small>}{!detail.Path && !source && <p className="muted">{copy.sourceMissing}</p>}</div>;
  }
  const network = sandbox.Info.Networks?.find(item => item.ID === detail.SourceID);
  if (!network) return <p className="muted">{copy.sourceMissing}</p>;
  return <NetworkDetails network={network} backend={sandbox.Info.Capabilities.NetworkBackend} />;
}
function NetworkDetails({ network, backend }: { backend?: string; network: SandboxInfo['Networks'][number] }) {
  const { t } = useCopy(), copy = useSandboxCopy();
  if(network.ID==='preset:network')return <div className="sandbox-network-detail"><p className="sandbox-resource-description">{backend === 'appcontainer-toggle' ? copy.windowsNetworkHelp : copy.nativeNetworkHelp}</p></div>;
  return <div className="sandbox-network-detail">
    <dl className="sandbox-network-facts">
      <div><dt>{copy.networkPolicy}</dt><dd>{networkName(network.ID, network.Name, copy)}</dd></div>
      <div><dt>{copy.networkProtocols}</dt><dd>{network.Target.Protocols.join(' / ').toUpperCase()}</dd></div>
    </dl>
    {networkDescription(network.ID, copy) && <p className="sandbox-resource-description">{networkDescription(network.ID, copy)}</p>}
    <details className="sandbox-network-advanced"><summary>{copy.advancedRules}</summary>
      <dl className="sandbox-network-rules"><dt>{copy.allowedAddresses}</dt><dd>{network.Target.Addresses.join(', ')}</dd><dt>{copy.allowedPorts}</dt><dd>{network.Target.Ports.join(', ')}</dd>
        <dt>{t.resources.excludedAddresses}</dt><dd>{network.Target.ExcludeAddresses?.join(', ') || t.none}</dd>
        <dt>{t.resources.excludedPorts}</dt><dd>{network.Target.ExcludePorts?.join(', ') || t.none}</dd>
      </dl>
      {network.ID === 'preset:host' && <p className="sandbox-resource-description">{copy.hostNameHelp}</p>}
      <p className="sandbox-resource-description">{copy.networkTransportHelp} {copy.networkHelp}</p>
    </details>
  </div>;
}

function networkName(id: string, name: string, copy: ReturnType<typeof useSandboxCopy>) {
  return id.startsWith('preset:') ? copy.presetNames[id.slice(7) as keyof typeof copy.presetNames] ?? name : name;
}
function networkDescription(id: string, copy: ReturnType<typeof useSandboxCopy>) {
  return id.startsWith('preset:') ? copy.presetDescriptions[id.slice(7) as keyof typeof copy.presetDescriptions] ?? '' : '';
}
function sourceOptions(sandbox: SandboxView, kind: SandboxKind, copy: ReturnType<typeof useSandboxCopy>) {
  if (kind === 'compute') return sandboxComputeState(sandbox.Info, sandbox.State) !== 'ready' ? [] : [{ value: 'compute', label: copy.compute }];
  if (kind === 'storage') return [...(sandbox.Info.Directories ?? []).map(item => ({ value: item.ID, label: `${item.Name} · ${item.ReadOnly ? copy.readOnly : copy.readWrite}` })), ...(sandbox.Info.AllowDirectoryPaths ? [{value: 'custom', label: copy.customDirectory}] : [])];
  return (sandbox.Info.Networks ?? []).map(item => ({ value: item.ID, label: networkName(item.ID, item.Name, copy), description: networkDescription(item.ID, copy) || `${item.Target.Protocols.join(' / ').toUpperCase()} · ${item.Target.Addresses.join(', ')} · ${item.Target.Ports.join(', ')}` }));
}
function AddSandboxResource({ sandbox, kind, onClose, onConnected }: { sandbox: SandboxView; kind: SandboxKind; onClose: () => void; onConnected: (resource: Resource) => void }) {
  const { t } = useCopy(), copy = useSandboxCopy(), options = sourceOptions(sandbox, kind, copy);
  const [source, setSource] = useState(options[0]?.value ?? ''), [name, setName] = useState(kind === 'compute' ? `${sandbox.Local ? copy.local : sandbox.Name} · ${copy.compute}` : kind === 'network' ? options[0]?.label ?? '' : '');
  const [directoryPath, setDirectoryPath] = useState('');
  const [directoryError, setDirectoryError] = useState<keyof typeof t.errorReasons>();
  const directoryRevision = useRef(0);
  const network = sandbox.Info.Networks?.find(item => item.ID === source);
  const title = kind === 'storage' ? copy.addDirectory : kind === 'network' ? copy.addNetwork : copy.enableCompute;
  const addResource = useMutation([sandbox.ID, kind, source, directoryPath, name]);
  async function submit() {
    const revision = directoryRevision.current;
    setDirectoryError(undefined);
    try {
      onConnected(await addResource<Resource>('/api/sandboxes/resource', { SandboxID: sandbox.ID, Kind: kind, SourceID: kind === 'storage' && source === 'custom' ? '' : source, ...(kind === 'storage' ? {Path: directoryPath.trim()} : {}), Name: name.trim() }));
    } catch (error) {
      if (kind === 'storage' && error instanceof APIError && error.reason.startsWith('directory_') && Object.hasOwn(t.errorReasons, error.reason)) {
        if (revision === directoryRevision.current) setDirectoryError(error.reason as keyof typeof t.errorReasons);
        throw new ActionCancelled();
      }
      throw error;
    }
  }
  return <EditDialog title={title} description={copy.notGranted} onClose={onClose} submitDisabled={!source || (kind === 'storage' && source === 'custom' && !directoryPath.trim())} onSubmit={submit}>
    <TextField label={t.name} value={name} onChange={event => setName(event.target.value)} required maxLength={256} />
    {kind !== 'compute' && <Select label={kind === 'network' ? t.sandbox.target : copy.source} value={source} onValueChange={value => { setSource(value); if (kind === 'storage') { directoryRevision.current++; setDirectoryPath(''); setDirectoryError(undefined); } if (kind === 'network' && (!name.trim() || name === options.find(item => item.value === source)?.label)) setName(options.find(item => item.value === value)?.label ?? ''); }} options={options} />}
    {kind === 'storage' && <TextField label={source === 'custom' ? copy.directoryPath : copy.subdirectory} description={source === 'custom' ? copy.directoryPathHelp : copy.subdirectoryHelp} error={directoryError ? t.errorReasons[directoryError] : undefined} value={directoryPath} onChange={event => { directoryRevision.current++; setDirectoryPath(event.target.value); setDirectoryError(undefined); }} required={source === 'custom'} maxLength={4096} />}
    {kind === 'network' && network && <><p className="muted sandbox-resource-description">{copy.automaticNetwork}</p><NetworkDetails network={network} backend={sandbox.Info.Capabilities.NetworkBackend} /></>}
  </EditDialog>;
}
function RenameSandbox({ sandbox, onClose }: { sandbox: SandboxView; onClose: () => void }) {
  const { t } = useCopy(), copy = useSandboxCopy(), [name, setName] = useState(sandbox.Name);
  const renameSandbox = useMutation([sandbox.ID, name]);
  return <EditDialog title={copy.rename} onClose={onClose} onSubmit={() => renameSandbox('/api/sandboxes/rename', { ID: sandbox.ID, Name: name.trim() }, sandbox.Version)}><TextField label={t.name} value={name} onChange={event => setName(event.target.value)} required maxLength={256} /></EditDialog>;
}
function RenameSandboxResource({ resource, onClose }: { resource: Resource; onClose: () => void }) {
  const { t } = useCopy(), copy = useSandboxCopy(), [name, setName] = useState(sandboxResourceName(resource, copy));
  const renameResource = useMutation([resource.ID, name, resource.Name, sandboxResourceName(resource, copy)]);
  return <EditDialog title={copy.rename} onClose={onClose} onSubmit={() => renameResource('/api/resources/update', { ID: resource.ID, Name: name.trim() === sandboxResourceName(resource, copy) ? resource.Name : name.trim() }, resource.Version)}><TextField label={t.name} value={name} onChange={event => setName(event.target.value)} required maxLength={256} /></EditDialog>;
}
