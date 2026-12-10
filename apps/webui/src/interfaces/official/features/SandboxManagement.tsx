import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import { Button, Checkbox, Dialog, ModalPresence, SecretField, Select, TextField } from '@molr/ui';
import { api, mutationKey } from '@molr/sdk';
import { useCopy } from '../../../state';
import { useErrorToast } from '../../../error-toasts';
import { useReauthentication } from '../components/ReauthenticationDialog';
import { Confirm, EditDialog, useAction } from '../components/common';
import { SandboxConnection } from './SandboxConnection';

type Method = 'https' | 'ssh' | 'docker' | 'wsl';
type Profile = {
  ID: string;
  CredentialID: string;
  Label: string;
  Host: string;
  User: string;
  Port: number;
  Fingerprint: string;
};
type Options = { Machine: string; OS: string; Profiles: Profile[] | null };
type Release = { Version: string; Commit: string; Digest: string };
type Operation = {
  ID: string;
  NodeID: string;
  Sequence: number;
  State: string;
  Stage: string;
  Action: string;
  Error: string;
  Active: number;
  Release: Release;
};
type Candidate = { File: string; Fingerprint: string; Revision: string };
type Preview = {
  Machine: string;
  Account: string;
  Keys: Candidate[];
  Hosts: { Alias: string; Host: string; User: string; Port: number; Problem: string; Identities: string[] }[];
};
const management = '/api/sandboxes/management';
function read<T>(Action: string, body: object = {}, signal?: AbortSignal) {
  return api.read<T>(management, { Action, ...body }, signal);
}
function change<T>(Action: string, body: object, Verification: string, key: string, version = 0) {
  return api.post<T>(management, {
    Action,
    ...body,
    Verification,
    Mutation: { IdempotencyKey: key, ExpectedVersion: version },
  });
}
function useLabels() {
  const { locale } = useCopy();
  return (zh: string, en: string) => (locale === 'zh' ? zh : en);
}
function useNodeOptions() {
  const [options, set] = useState<Options>();
  const [error, setError] = useState<unknown>();
  const [generation, reload] = useState(0);
  useEffect(() => {
    const abort = new AbortController();
    read<Options>('options', {}, abort.signal)
      .then(set)
      .catch((e) => {
        if (!abort.signal.aborted) setError(e);
      });
    return () => abort.abort();
  }, [generation]);
  useErrorToast(error);
  return { options, reload: () => reload((v) => v + 1) };
}

export function SandboxChooser({
  onClose,
  onConnected,
}: {
  onClose: () => void;
  onConnected: (id: string, managed?: boolean) => void;
}) {
  const [method, setMethod] = useState<Method>('ssh');
  const { options, reload } = useNodeOptions();
  const l = useLabels();
  const modes = [
    { value: 'ssh' as const, label: 'SSH' },
    { value: 'docker' as const, label: l('Docker（本机）', 'Docker (local)') },
    ...(options?.OS === 'windows' ? [{ value: 'wsl' as const, label: l('WSL（本机）', 'WSL (local)') }] : []),
    { value: 'https' as const, label: l('HTTPS 地址和连接码', 'HTTPS address and connection code') },
  ];
  const select = (
    <Select
      label={l('连接方式', 'Connection method')}
      description={options ? l('Runtime 主机', 'Runtime host') + ' · ' + options.Machine : undefined}
      value={method}
      onValueChange={setMethod}
      options={modes}
    />
  );
  if (method === 'https')
    return <SandboxConnection leading={select} onClose={onClose} onConnected={onConnected} />;
  return (
    <ManagedConnect
      key={method}
      method={method}
      options={options}
      reload={reload}
      leading={select}
      onClose={onClose}
      onConnected={(id) => onConnected(id, true)}
    />
  );
}

function ManagedConnect({
  method,
  options,
  reload,
  leading,
  onClose,
  onConnected,
}: {
  method: Method;
  options: Options | undefined;
  reload: () => void;
  leading: ReactNode;
  onClose: () => void;
  onConnected: (id: string) => void;
}) {
  const l = useLabels(),
    auth = useReauthentication(),
    action = useAction();
  const [host, setHost] = useState(''),
    [user, setUser] = useState(''),
    [port, setPort] = useState('22'),
    [name, setName] = useState('');
  const [profile, setProfile] = useState<Profile>(),
    [password, setPassword] = useState(''),
    [rememberPassword, setRememberPassword] = useState(false),
    [credentialDialog, setCredentialDialog] = useState(false);
  const [pin, setPin] = useState<{ binding: string; Fingerprint: string; Known: boolean }>(),
    [confirmed, setConfirmed] = useState(false),
    [deps, setDeps] = useState(false);
  const [choices, setChoices] = useState<{ ID: string; Name: string }[]>([]),
    [choice, setChoice] = useState(method === 'docker' ? 'new' : ''),
    [discoveryError, setDiscoveryError] = useState<unknown>();
  const binding = JSON.stringify([host, user, port]);
  const verified = pin?.binding === binding ? pin : undefined;
  const [key] = useState(mutationKey);
  useEffect(() => {
    if (method === 'ssh') return;
    const c = new AbortController();
    read<{ ID: string; Name: string }[]>('targets', { Target: { Method: method } }, c.signal)
      .then((v) => {
        setChoices(v);
        if (method === 'wsl' && v.length === 1) setChoice(v[0].ID);
      })
      .catch((e) => {
        if (!c.signal.aborted) setDiscoveryError(e);
      });
    return () => c.abort();
  }, [method]);
  useErrorToast(action.error || discoveryError);
  function select(p: Profile) {
    setProfile(p);
    if (p.Host) {
      setHost(p.Host);
      setPort(String(p.Port));
      setUser(p.User);
    }
    setConfirmed(false);
  }
  const target = {
    Method: method,
    Host: host,
    User: user,
    Port: Number(port),
    HostKey: verified?.Fingerprint ?? '',
    CredentialID: profile?.CredentialID ?? '',
    Container: method === 'docker' && choice !== 'new' ? choice : '',
    Dedicated: method === 'docker' && choice === 'new',
    Distribution: method === 'wsl' ? choice : '',
  };
  const ready =
    method === 'ssh'
      ? !!verified && (verified.Known || confirmed) && !!(profile?.CredentialID || password)
      : !!choice && !discoveryError;
  return (
    <>
      <EditDialog
        title={l('连接沙盒', 'Connect sandbox')}
        onClose={onClose}
        notifyOnSave={false}
        submitLabel={l('连接并安装', 'Connect and install')}
        submitDisabled={!ready}
        onSubmit={async () => {
          if (method === 'ssh' && !target.CredentialID) {
            const saved = await change<Profile>(
              'ssh-save',
              { Name: user + '@' + host, Password: password, Remember: rememberPassword, Target: target },
              await auth.verify('credential.put'),
              key + '-credential',
            );
            target.CredentialID = saved.CredentialID;
            setProfile(saved);
            setPassword('');
            reload();
          }
          const op = await change<Operation>(
            'install',
            {
              Name: name.trim() || host || choices.find((v) => v.ID === choice)?.Name || 'Docker',
              Target: target,
              InstallDependencies: deps,
            },
            await auth.verify('credential.put'),
            key,
          );
          onConnected(op.NodeID);
        }}
      >
        {leading}
        {method === 'ssh' ? (
          <>
            <Select
              label={l('SSH 凭证', 'SSH credential')}
              value={profile?.ID ?? ''}
              options={[
                { value: '', label: l('使用登录密码', 'Use login password') },
                ...(options?.Profiles ?? []).map((p) => ({ value: p.ID, label: p.Label })),
              ]}
              onValueChange={(id) => {
                const p = options?.Profiles?.find((v) => v.ID === id);
                if (p) select(p);
                else setProfile(undefined);
              }}
            />
            <Button variant="secondary" onClick={() => setCredentialDialog(true)}>
              {l('从 Runtime 本机导入', 'Import from Runtime host')}
            </Button>
            <TextField
              label={l('主机', 'Host')}
              value={host}
              onChange={(e) => setHost(e.target.value.trim())}
              required
            />
            <TextField
              label={l('SSH 端口', 'SSH port')}
              type="number"
              min={1}
              max={65535}
              value={port}
              onChange={(e) => setPort(e.target.value)}
              required
            />
            <TextField
              label={l('登录账号', 'Login user')}
              value={user}
              onChange={(e) => setUser(e.target.value)}
              required
            />
            {!profile?.CredentialID && (
              <SecretField
                name="sandbox-ssh-password"
                label={l('SSH 登录密码', 'SSH login password')}
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                required
              />
            )}
            {!profile?.CredentialID && (
              <Checkbox
                label={l('加密保存登录密码以便自动重连', 'Save encrypted password for reconnection')}
                checked={rememberPassword}
                onChange={(e) => setRememberPassword(e.target.checked)}
              />
            )}
            <Button
              variant="secondary"
              loading={action.busy}
              disabled={!host || !user}
              onClick={() =>
                void action.run(
                  async () => {
                    setConfirmed(false);
                    const result = await read<{ Fingerprint: string; Known: boolean }>('ssh-probe', {
                      Target: target,
                    });
                    setPin({ ...result, binding });
                  },
                  undefined,
                  false,
                )
              }
            >
              {l('检查 SSH 主机身份', 'Check SSH host identity')}
            </Button>
            {verified && (
              <>
                <p className="muted">
                  {verified.Known ? 'known_hosts · ' : ''}
                  {verified.Fingerprint}
                </p>
                {!verified.Known && (
                  <Checkbox
                    label={l('已核对这台主机的指纹', 'I verified this host fingerprint')}
                    checked={confirmed}
                    onChange={(e) => setConfirmed(e.target.checked)}
                  />
                )}
              </>
            )}
            <Checkbox
              label={l('允许补齐缺少的 Linux 系统依赖', 'Allow installation of missing Linux dependencies')}
              checked={deps}
              onChange={(e) => setDeps(e.target.checked)}
            />
          </>
        ) : (
          <Select
            label={method === 'docker' ? l('容器', 'Container') : l('WSL 发行版', 'WSL distribution')}
            value={choice}
            onValueChange={setChoice}
            options={[
              ...(method === 'docker'
                ? [{ value: 'new', label: l('创建专用容器', 'Create dedicated container') }]
                : []),
              ...choices.map((v) => ({ value: v.ID, label: v.Name })),
            ]}
          />
        )}
        <TextField
          label={l('沙盒名称', 'Sandbox name')}
          value={name}
          onChange={(e) => setName(e.target.value)}
          maxLength={256}
          placeholder={host || choices.find((v) => v.ID === choice)?.Name || 'Docker'}
        />
      </EditDialog>
      {auth.dialog}
      <ModalPresence>
        {credentialDialog && (
          <SSHCredentials
            importing
            onClose={() => setCredentialDialog(false)}
            onSelected={(p) => {
              select(p);
              reload();
              setCredentialDialog(false);
            }}
          />
        )}
      </ModalPresence>
    </>
  );
}

export function SSHCredentials({
  onClose,
  onSelected,
  importing = false,
}: {
  onClose: () => void;
  onSelected?: (p: Profile) => void;
  importing?: boolean;
}) {
  const l = useLabels(),
    auth = useReauthentication(),
    a = useAction(),
    { options, reload } = useNodeOptions();
  const [preview, setPreview] = useState<Preview>(),
    [alias, setAlias] = useState(''),
    [file, setFile] = useState(''),
    [label, setLabel] = useState(''),
    [pass, setPass] = useState(''),
    [remember, setRemember] = useState(false),
    [selected, setSelected] = useState('');
  const [deleting, setDeleting] = useState<Profile>();
  const [loading, setLoading] = useState(importing),
    [error, setError] = useState<unknown>(),
    [refs, setRefs] = useState<string[]>([]);
  const source = preview?.Hosts.find((h) => h.Alias === alias),
    key = preview?.Keys.find((k) => k.File === file),
    saved = options?.Profiles?.find((v) => v.ID === selected);
  useEffect(() => {
    if (!loading) return;
    const c = new AbortController();
    read<Preview>('ssh-preview', {}, c.signal)
      .then(setPreview)
      .catch((e) => {
        if (!c.signal.aborted) setError(e);
      });
    return () => c.abort();
  }, [loading]);
  useEffect(() => {
    setRefs([]);
    if (!saved) return;
    const c = new AbortController();
    read<string[]>('ssh-references', { ProfileID: saved.ID }, c.signal)
      .then(setRefs)
      .catch((e) => {
        if (!c.signal.aborted) setError(e);
      });
    return () => c.abort();
  }, [saved?.ID]);
  useErrorToast(a.error || error);
  return (
    <>
      <Dialog
        open
        title={l('SSH 凭证', 'SSH credentials')}
        onOpenChange={(open) => {
          if (!open && !a.busy) onClose();
        }}
        dismissible={!a.busy}
      >
        <div className="editor">
          {preview ? (
            <>
              <p className="muted">
                {preview.Account}@{preview.Machine} · .ssh/
              </p>
              <Select
                searchable
                label={l('主机配置', 'Host configuration')}
                value={alias}
                onValueChange={(id) => {
                  setAlias(id);
                  const h = preview.Hosts.find((v) => v.Alias === id);
                  setLabel(id);
                  setFile(h?.Identities.find((f) => preview.Keys.some((k) => k.File === f)) ?? '');
                }}
                options={[
                  { value: '', label: l('仅导入密钥', 'Import key only') },
                  ...preview.Hosts.map((h) => ({
                    value: h.Alias,
                    label: h.Alias,
                    description: h.Problem || h.User + '@' + h.Host + ':' + h.Port,
                    disabled: !!h.Problem,
                  })),
                ]}
              />
              <Select
                searchable
                label={l('密钥文件', 'Key file')}
                value={file}
                onValueChange={(v) => {
                  setFile(v);
                  if (!label) setLabel(v);
                }}
                options={[
                  { value: '', label: l('仅导入主机配置', 'Import host only') },
                  ...preview.Keys.map((k) => ({ value: k.File, label: k.File, description: k.Fingerprint })),
                ]}
              />
              {source && (
                <p className="muted">
                  {source.User}@{source.Host}:{source.Port}
                </p>
              )}
              <TextField label={l('名称', 'Name')} value={label} onChange={(e) => setLabel(e.target.value)} />
              {key && (
                <>
                  <SecretField
                    name="ssh-import-passphrase"
                    label={l('密钥口令（加密密钥）', 'Passphrase (encrypted key)')}
                    value={pass}
                    onChange={(e) => setPass(e.target.value)}
                  />
                  {pass && (
                    <Checkbox
                      label={l('加密保存口令以便自动重连', 'Save encrypted passphrase for reconnection')}
                      checked={remember}
                      onChange={(e) => setRemember(e.target.checked)}
                    />
                  )}
                </>
              )}
              <Button
                disabled={!label.trim() || !(key || source)}
                loading={a.busy}
                onClick={() =>
                  void a.run(
                    async () => {
                      const p = await change<Profile>(
                        'ssh-save',
                        {
                          Name: label,
                          File: key?.File,
                          Revision: key?.Revision,
                          Passphrase: pass,
                          Remember: remember,
                          Target: { Host: source?.Host, User: source?.User, Port: source?.Port },
                        },
                        await auth.verify('credential.put'),
                        mutationKey(),
                      );
                      setPass('');
                      setSelected(p.ID);
                      setLabel(p.Label);
                      setPreview(undefined);
                      setLoading(false);
                      reload();
                      onSelected?.(p);
                    },
                    undefined,
                    false,
                  )
                }
              >
                {l('导入所选项目', 'Import selection')}
              </Button>
            </>
          ) : (
            <>
              <Select
                label={l('已保存的凭证', 'Saved credentials')}
                value={selected}
                onValueChange={(id) => {
                  setSelected(id);
                  setLabel(options?.Profiles?.find((v) => v.ID === id)?.Label ?? '');
                }}
                options={(options?.Profiles ?? []).map((p) => ({
                  value: p.ID,
                  label: p.Label,
                  description: p.Fingerprint || p.Host,
                }))}
              />
              {saved && (
                <>
                  <TextField
                    label={l('名称', 'Name')}
                    value={label}
                    onChange={(e) => setLabel(e.target.value)}
                  />
                  {!!refs.length && (
                    <p className="muted">
                      {l('使用此凭证的节点', 'Nodes using this credential')} · {refs.join(', ')}
                    </p>
                  )}
                  <div className="form-actions">
                    <Button
                      variant="secondary"
                      disabled={label === saved.Label || !label.trim()}
                      onClick={() =>
                        void a.run(async () => {
                          await change(
                            'ssh-rename',
                            { ProfileID: saved.ID, Name: label },
                            await auth.verify('credential.put'),
                            mutationKey(),
                          );
                          reload();
                        })
                      }
                    >
                      {l('保存名称', 'Save name')}
                    </Button>
                    <Button variant="danger" disabled={!!refs.length} onClick={() => setDeleting(saved)}>
                      {l('删除凭证', 'Delete credential')}
                    </Button>
                  </div>
                </>
              )}
              <Button
                variant="secondary"
                loading={loading && !error}
                onClick={() => {
                  setError(null);
                  setLoading(true);
                  if (loading)
                    void a.run(async () => setPreview(await read<Preview>('ssh-preview')), undefined, false);
                }}
              >
                {l('从 Runtime 本机导入', 'Import from Runtime host')}
              </Button>
            </>
          )}
        </div>
      </Dialog>
      <ModalPresence>
        {deleting && (
          <Confirm
            danger
            title={l('删除 SSH 凭证', 'Delete SSH credential')}
            description={
              l('删除此 Runtime 中的凭证副本', 'Remove this credential from this Runtime') +
              ' · ' +
              deleting.Label
            }
            onClose={() => setDeleting(undefined)}
            onConfirm={async () => {
              await change(
                'ssh-forget',
                { ProfileID: deleting.ID },
                await auth.verify('credential.delete'),
                mutationKey(),
              );
              setSelected('');
              reload();
            }}
          />
        )}
      </ModalPresence>
      {auth.dialog}
    </>
  );
}
