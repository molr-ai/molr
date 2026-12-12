import { useEffect, useState } from 'react';
import { Alert, Button, Checkbox, Dialog, SecretField, Select, TextField } from '@molr/ui';
import { api, mutationKey } from '@molr/sdk';
import type { SandboxView } from '@molr/sdk';
import { useErrorToast } from '../../../error-toasts';
import { useCopy, useData } from '../../../state';
import { useReauthentication } from '../components/ReauthenticationDialog';
import { useAction } from '../components/common';

type NodeRelease = { Version: string; Commit: string; Digest: string };
type Operation = {
  ID: string;
  NodeID: string;
  Sequence: number;
  State: string;
  Stage: string;
  Action: string;
  Error: string;
  ErrorReason?: string;
  Active: number;
};
type Target = {
  Method: string;
  Host: string;
  User: string;
  Distribution: string;
  Container: string;
  Instance: string;
  Dedicated: boolean;
  CredentialID: string;
};
type Inspect = { Node: SandboxView; Target: Target | null; Operation: Operation };
const path = '/api/sandboxes/management';
export const stages: Record<string, [string, string]> = {
  checking: ['检查节点', 'Checking node'],
  staging: ['准备并传输发行包', 'Preparing and transferring release'],
  waiting: ['等待当前任务结束', 'Waiting for running tasks'],
  switching: ['维护服务端', 'Preparing restart'],
  applying: ['应用发行包', 'Applying release'],
  verifying: ['验证身份和能力', 'Verifying identity and capabilities'],
  restoring: ['恢复旧版本', 'Restoring previous version'],
};

export function SandboxMaintenance({
  id,
  onClose,
  onChanged,
}: {
  id: string;
  onClose: () => void;
  onChanged: () => void;
}) {
  const { locale, t } = useCopy(),
    zh = locale === 'zh',
    l = (a: string, b: string) => (zh ? a : b);
  const { invalidateTopics } = useData();
  const auth = useReauthentication(),
    a = useAction();
  const [info, setInfo] = useState<Inspect>(),
    [op, setOp] = useState<Operation>(),
    [release, setRelease] = useState<NodeRelease>(),
    [err, setErr] = useState<unknown>();
  const [confirming, setConfirming] = useState(false),
    [purge, setPurge] = useState(false),
    [confirm, setConfirm] = useState(''),
    [pass, setPass] = useState(''),
    [deps, setDeps] = useState(false);
  const [plan, setPlan] = useState<{ Remove: string[]; Retain: string[]; Active: number }>();
  const [generation, refresh] = useState(0),
    [profiles, setProfiles] = useState<{ ID: string; Label: string; CredentialID: string }[]>([]),
    [selected, setSelected] = useState('');
  useEffect(() => {
    const c = new AbortController();
    api
      .read<Inspect>(path, { Action: 'inspect', ID: id }, c.signal)
      .then((v) => {
        setInfo(v);
        setOp(v.Operation.ID ? v.Operation : undefined);
      })
      .catch((e) => {
        if (!c.signal.aborted) setErr(e);
      });
    return () => c.abort();
  }, [id, generation]);
  useEffect(() => {
    if (info?.Target?.Method !== 'ssh') return;
    const c = new AbortController();
    api
      .read<{ Profiles: typeof profiles }>(path, { Action: 'options' }, c.signal)
      .then((v) => setProfiles(v.Profiles ?? []))
      .catch((e) => {
        if (!c.signal.aborted) setErr(e);
      });
    return () => c.abort();
  }, [info?.Target?.Method]);
  useEffect(() => {
    if (op?.State === 'done' && (op.Action === 'install' || op.Action === 'reinstall')) invalidateTopics(['resources']);
  }, [op?.ID, op?.State, op?.Action, invalidateTopics]);
  useEffect(() => {
    if (!op || op.State !== 'running') return;
    const c = new AbortController();
    api
      .read<Operation>('/api/sandboxes/maintenance/wait', { ID: op.ID, Sequence: op.Sequence }, c.signal)
      .then((next) => {
        if (c.signal.aborted) return;
        setOp(next);
        if (next.State !== 'running' && next.State !== 'interrupted') {
          refresh((v) => v + 1);
          onChanged();
        }
      })
      .catch((e) => {
        if (!c.signal.aborted) setErr(e);
      });
    return () => c.abort();
  }, [op?.ID, op?.Sequence, op?.State, id]);
  useErrorToast(err || a.error);
  const busy = op?.State === 'running',
    target = info?.Target,
    node = info?.Node;
  async function submit(Action: string, body: object = {}) {
    const proof = await auth.verify(Action === 'ssh-unbind' ? 'credential.delete' : 'credential.put');
    const result = await api.post<Operation | null>(path, {
      Action,
      ID: id,
      Verification: proof,
      Mutation: { IdempotencyKey: mutationKey(), ExpectedVersion: node?.Version ?? 0 },
      ...body,
    });
    if (result?.ID) setOp(result);
    setConfirming(false);
    setPass('');
    onChanged();
  }
  return (
    <>
      <Dialog
        open
        title={l('服务端维护', 'Server maintenance')}
        onOpenChange={(open) => {
          if (!open) onClose();
        }}
      >
        <div className="editor">
          {node && (
            <>
              <p>
                {node.Name} · {node.Endpoint}
              </p>
              <p className="muted">
                {l('当前版本', 'Installed version')} · {node.Info.Build?.version || '—'}
              </p>
            </>
          )}
          {op && (
            <Alert
              title={
                op.State === 'failed'
                  ? l('维护失败', 'Maintenance failed')
                  : op.State === 'interrupted'
                    ? l('维护已中断', 'Maintenance interrupted')
                    : op.State === 'done'
                      ? l('维护完成', 'Maintenance complete')
                      : (stages[op.Stage]?.[zh ? 0 : 1] ?? op.Stage)
              }
              tone={op.State === 'failed' ? 'danger' : op.State === 'done' ? 'positive' : 'neutral'}
            >
              {op.ErrorReason === 'sandbox_manual_install' ? t.errorReasons.sandbox_manual_install : op.Error ||
                (busy && op.Stage === 'waiting'
                  ? l('运行中的操作', 'Active operations') + ' · ' + op.Active
                  : undefined)}
            </Alert>
          )}
          {busy && op?.Stage === 'waiting' && (
            <div className="form-actions">
              <Button
                variant="secondary"
                onClick={() => void a.run(() => submit('cancel', { ID: op.ID }), undefined, false)}
              >
                {l('取消维护', 'Cancel maintenance')}
              </Button>
              <Button
                variant="danger"
                onClick={() => void a.run(() => submit('stop-tasks', { ID: op.ID }), undefined, false)}
              >
                {l('结束任务并继续', 'End tasks and continue')}
              </Button>
            </div>
          )}
          {node && !busy && (
            <>
              {target?.Method === 'ssh' && (
                <>
                  <Select
                    label={l('更换 SSH 凭证', 'Replace SSH credential')}
                    value={selected}
                    onValueChange={setSelected}
                    options={profiles
                      .filter((x) => x.CredentialID && x.CredentialID !== target.CredentialID)
                      .map((x) => ({ value: x.ID, label: x.Label }))}
                  />
                  {selected && (
                    <Button
                      variant="secondary"
                      onClick={() =>
                        void a.run(async () => {
                          await submit('ssh-bind', { ProfileID: selected });
                          setSelected('');
                          refresh((v) => v + 1);
                        })
                      }
                    >
                      {l('验证并更换', 'Verify and replace')}
                    </Button>
                  )}
                  {target.CredentialID && ['disconnected', 'uninstalled', 'repair'].includes(node.State) && (
                    <Button
                      variant="secondary"
                      onClick={() =>
                        void a.run(async () => {
                          await submit('ssh-unbind');
                          refresh((v) => v + 1);
                        })
                      }
                    >
                      {l('解除凭证绑定', 'Unlink credential')}
                    </Button>
                  )}
                  <SecretField
                    name="unlock-sandbox-ssh"
                    label={l('登录密码或密钥口令', 'SSH password or key passphrase')}
                    value={pass}
                    onChange={(e) => setPass(e.target.value)}
                  />
                  {pass && (
                    <Button
                      variant="secondary"
                      onClick={() => void a.run(() => submit('ssh-unlock', { Passphrase: pass }))}
                    >
                      {l('解锁', 'Unlock')}
                    </Button>
                  )}
                </>
              )}
              {!target && (
                <Button
                  variant="secondary"
                  onClick={() =>
                    void a.run(
                      async () => setRelease(await api.read<NodeRelease>(path, { Action: 'check', ID: id })),
                      undefined,
                      false,
                    )
                  }
                >
                  {l('检查更新', 'Check for updates')}
                </Button>
              )}
              {!target && release && (
                <p>
                  {l('目标版本', 'Target version')} · {release.Version}
                </p>
              )}
              {!target && (
                <p>
                  {l(
                    '请在目标机按原部署方式更新或卸载，再重新检查连接。',
                    'Update or uninstall on the target using its original deployment method, then recheck the connection.',
                  )}
                </p>
              )}
              {target && node.State !== 'purged' && (
                <>
                  {target.Method === 'ssh' && (
                    <Checkbox
                      label={l('允许补齐 Linux 系统依赖', 'Allow installation of missing Linux dependencies')}
                      checked={deps}
                      onChange={(e) => setDeps(e.target.checked)}
                    />
                  )}
                  {op?.State === 'interrupted' || op?.State === 'failed' ? (
                    <Button
                      variant="secondary"
                      onClick={() =>
                        void a.run(() => submit('resume', { InstallDependencies: deps }), undefined, false)
                      }
                    >
                      {l('恢复维护', 'Resume maintenance')}
                    </Button>
                  ) : null}
                  {!['uninstalled', 'repair'].includes(node.State) && (
                    <Button
                      variant="secondary"
                      loading={a.busy}
                      onClick={() =>
                        void a.run(
                          async () => {
                            setRelease(await api.read<NodeRelease>(path, { Action: 'check', ID: id }));
                          },
                          undefined,
                          false,
                        )
                      }
                    >
                      {l('检查更新', 'Check for updates')}
                    </Button>
                  )}
                  {release && (
                    <>
                      <p>
                        {l('目标版本', 'Target version')} · {release.Version}
                      </p>
                      <Button
                        disabled={
                          node.Info.Build?.version === release.Version &&
                          node.Info.Build.commit === release.Commit
                        }
                        onClick={() =>
                          void a.run(
                            () =>
                              submit('update', {
                                Version: release.Version,
                                Digest: release.Digest,
                                InstallDependencies: deps,
                              }),
                            undefined,
                            false,
                          )
                        }
                      >
                        {l('更新服务端', 'Update server')}
                      </Button>
                    </>
                  )}
                  {node.State === 'disconnected' && (
                    <Button
                      onClick={() =>
                        void a.run(async () => {
                          await submit('reconnect');
                          refresh((v) => v + 1);
                        })
                      }
                    >
                      {l('重新连接', 'Reconnect')}
                    </Button>
                  )}
                  {node.State === 'uninstalled' && (
                    <Button
                      onClick={() =>
                        void a.run(() => submit('reinstall', { InstallDependencies: deps }), undefined, false)
                      }
                    >
                      {l('重新安装', 'Reinstall')}
                    </Button>
                  )}
                  {confirming ? (
                    <>
                      <Alert tone="warning" title={l('卸载服务端', 'Uninstall server')}>
                        {l(
                          '将停止此节点并移除受管程序。默认保留配置、节点身份和数据。',
                          'Stops this node and removes its managed program. Configuration, identity and data are retained by default.',
                        )}
                      </Alert>
                      {plan && (
                        <>
                          <p>
                            {l('将移除', 'Will remove')} · {plan.Remove.join(', ')}
                          </p>
                          <p>
                            {l('默认保留', 'Retained by default')} · {plan.Retain.join(', ')}
                          </p>
                          {plan.Active > 0 && (
                            <p>
                              {l('运行中的操作', 'Active operations')} · {plan.Active}
                            </p>
                          )}
                        </>
                      )}
                      <Checkbox
                        label={l('同时清除实例私有数据', 'Also purge private instance data')}
                        checked={purge}
                        onChange={(e) => setPurge(e.target.checked)}
                      />
                      {purge && (
                        <TextField
                          label={l('输入名称确认清除', 'Enter the node name to confirm purge')}
                          value={confirm}
                          onChange={(e) => setConfirm(e.target.value)}
                          description={node.Name}
                        />
                      )}
                      <div className="form-actions">
                        <Button variant="secondary" onClick={() => setConfirming(false)}>
                          {l('取消', 'Cancel')}
                        </Button>
                        <Button
                          variant="danger"
                          disabled={purge && confirm !== node.Name}
                          onClick={() =>
                            void a.run(
                              () => submit('uninstall', { Purge: purge, Confirm: confirm }),
                              undefined,
                              false,
                            )
                          }
                        >
                          {purge
                            ? l('卸载并清除数据', 'Uninstall and purge')
                            : l('卸载并保留数据', 'Uninstall and retain data')}
                        </Button>
                      </div>
                    </>
                  ) : (
                    <Button
                      variant="secondary"
                      onClick={() =>
                        void a.run(
                          async () => {
                            const preview = await api.read<{
                              Remove: string[];
                              Retain: string[];
                              Active: number;
                            }>(path, { Action: 'uninstall-plan', ID: id });
                            setPlan(preview);
                            setConfirming(true);
                          },
                          undefined,
                          false,
                        )
                      }
                    >
                      {l('卸载服务端', 'Uninstall server')}
                    </Button>
                  )}
                </>
              )}
            </>
          )}
        </div>
      </Dialog>
      {auth.dialog}
    </>
  );
}
