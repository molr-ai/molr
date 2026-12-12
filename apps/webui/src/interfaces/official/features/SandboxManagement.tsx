import { useEffect, useRef, useState } from 'react';
import { Box, ChevronRight, Link2, Server, Terminal } from 'lucide-react';
import type { SandboxView } from '@molr/sdk';
import { stages } from './SandboxMaintenance';
import {
  Alert,
  ChatCopyButton,
  RadioGroup,
  SegmentedControl,
  SearchField,
  Button,
  Checkbox,
  Dialog,
  ModalPresence,
  SecretField,
  Select,
  TextField,
} from '@molr/ui';
import { api, mutationKey } from '@molr/sdk';
import { useCopy, useData } from '../../../state';
import { useErrorToast } from '../../../error-toasts';
import { useReauthentication } from '../components/ReauthenticationDialog';
import { Confirm, Loading, useAction } from '../components/common';
import { CapabilitySummary, ConnectionDialog, useHttpsConnection } from './SandboxConnection';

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
type Options = { ManualInstallOnly: boolean; Machine: string; OS: string; Profiles: Profile[] | null };
type Release = { Version: string; Commit: string; Digest: string };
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
    setError(undefined);
    const abort = new AbortController();
    read<Options>('options', {}, abort.signal)
      .then(set)
      .catch((e) => {
        if (!abort.signal.aborted) setError(e);
      });
    return () => abort.abort();
  }, [generation]);
  useErrorToast(error);
  return { options, error, reload: () => reload((v) => v + 1) };
}

export function SandboxChooser({
  onClose,
  onConnected,
}: {
  onClose: () => void;
  onConnected: (id: string, maintenance?: boolean) => void;
}) {
  const { t } = useCopy();
  const { options, reload, error: optionsError } = useNodeOptions(),
    l = useLabels(),
    auth = useReauthentication();
  const [method, setMethod] = useState<Method>();
  const [op, setOp] = useState<Operation>();
  const [connected, setConnected] = useState('');
  const https = useHttpsConnection(setConnected);
  const [host, setHost] = useState(''),
    [user, setUser] = useState(''),
    [port, setPort] = useState('22');
  const [names, setNames] = useState<Partial<Record<Method, string>>>({});
  const [login, setLogin] = useState<'password' | 'saved' | 'key'>('password');
  const { preview, failed, retry: retryPreview } = useSSHPreview(method === 'ssh' && !op);
  const [keyInput, setKeyInput] = useState(blankKey);
  const candidate = login === 'key' ? selectedKey(preview?.Keys ?? [], keyInput) : undefined;
  const [showImport, setShowImport] = useState(false);
  const [profile, setProfile] = useState<Profile>(),
    [password, setPassword] = useState(''),
    [remember, setRemember] = useState(false);
  useEffect(() => {
    if (method !== 'ssh') setKeyInput(blankKey);
  }, [method]);
  const [pin, setPin] = useState<{ Fingerprint: string; Known: boolean }>(),
    [confirmed, setConfirmed] = useState(false),
    [deps, setDeps] = useState(false);
  const [choices, setChoices] = useState<{ ID: string; Name: string }[]>(),
    [docker, setDocker] = useState('new'),
    [wsl, setWsl] = useState('');
  const [discoveryError, setDiscoveryError] = useState<unknown>(),
    [attempt, retry] = useState(0);
  const [key] = useState(mutationKey);
  const [credentialKey, setCredentialKey] = useState(mutationKey);
  const revision = useRef(0);
  const identity = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (pin) identity.current?.scrollIntoView({ block: 'nearest' });
  }, [pin]);
  function resetPin() {
    revision.current++;
    setPin(undefined);
    setConfirmed(false);
  }
  function select(p: Profile) {
    setProfile(p);
    setLogin(p.CredentialID ? 'saved' : 'password');
    setRemember(false);
    setKeyInput(blankKey);
    if (p.Host) {
      setPassword('');
      setHost(p.Host);
      setPort(String(p.Port));
      setUser(p.User);
      resetPin();
    }
  }
  useEffect(() => {
    if (method !== 'docker' && method !== 'wsl') return;
    const c = new AbortController();
    read<{ ID: string; Name: string }[]>('targets', { Target: { Method: method } }, c.signal)
      .then((list) => {
        if (c.signal.aborted) return;
        list ??= [];
        setChoices(list);
        if (method === 'wsl')
          setWsl((old) => (list.length === 1 ? list[0].ID : list.some((v) => v.ID === old) ? old : ''));
        else setDocker((old) => (list.some((v) => v.ID === old) ? old : 'new'));
      })
      .catch((e) => {
        if (!c.signal.aborted) setDiscoveryError(e);
      });
    return () => c.abort();
  }, [method, attempt]);
  useErrorToast(discoveryError);
  const modes = [
    {
      id: 'ssh',
      icon: Server,
      title: l('远程服务器', 'Remote server'),
      hint: l('通过 SSH 登录并自动安装沙盒', 'Sign in with SSH and install the sandbox'),
    },
    {
      id: 'docker',
      icon: Box,
      title: l('Docker 容器', 'Docker container'),
      hint: l('在 Molr 所在主机创建或使用已有容器', 'Create or use a container on the Molr host'),
    },
    {
      id: 'wsl',
      icon: Terminal,
      title: 'WSL',
      hint: l('使用 Molr 所在主机的 Linux 发行版', 'Use a Linux distribution on the Molr host'),
    },
    {
      id: 'https',
      icon: Link2,
      title: l('已部署的沙盒', 'Existing sandbox'),
      hint: l('使用 HTTPS 地址和连接码接入', 'Use an HTTPS address and connection code'),
    },
  ] as const;
  const machine = options && (
    <p className="muted">
      {l('Molr 所在主机', 'Molr host')} · {options.Machine}
    </p>
  );
  function finish(id: string, maintenance = false) {
    onConnected(id, maintenance);
    onClose();
  }
  if (op || connected)
    return (
      <InstallResult
        initial={op}
        connectExisting={() => { setOp(undefined); setMethod('https'); }}
        dependencies={deps && method === 'ssh'}
        id={op?.NodeID || connected}
        finish={finish}
      />
    );
  if (!method)
    return (
      <ConnectionDialog title={l('连接沙盒', 'Connect sandbox')} onClose={onClose}>
        {options?.ManualInstallOnly && <Alert tone="neutral" title={t.errorReasons.sandbox_manual_install} />}
        <div className="sandbox-methods">
          {modes
            .filter((m) => m.id !== 'wsl' || options?.OS === 'windows')
            .map(({ id, title, hint, icon: Icon }) => (
              <button
                type="button"
                key={id}
                disabled={id !== 'https' && (!options || options.ManualInstallOnly)}
                onClick={() => {
                  setChoices(undefined);
                  setDiscoveryError(undefined);
                  setMethod(id);
                }}
              >
                <Icon size={21} />
                <span>
                  <strong>{title}</strong>
                  <small>{hint}</small>
                </span>
                <ChevronRight size={16} />
              </button>
            ))}
        </div>
        {machine}
        {!!optionsError && !options && (
          <Button variant="secondary" onClick={reload}>
            {l('重新检测 Molr 主机', 'Retry host detection')}
          </Button>
        )}
      </ConnectionDialog>
    );
  const title = modes.find((m) => m.id === method)!.title;
  const back = () => {
    setMethod(undefined);
    resetPin();
  };
  if (method === 'https') return <ConnectionDialog {...https} title={title} back={back} onClose={onClose} />;
  const ssh = method === 'ssh',
    choice = method === 'docker' ? docker : wsl;
  const selected = choices?.find((v) => v.ID === choice);
  const dedicated = method === 'docker' && docker === 'new';
  const fallback = ssh ? host : dedicated ? 'Docker' : selected?.Name;
  const credential = login === 'saved' ? profile?.CredentialID : undefined;
  const target = ssh
    ? {
        Method: method,
        Host: host,
        User: user.trim(),
        Port: Number(port),
        HostKey: pin?.Fingerprint ?? '',
        CredentialID: credential ?? '',
      }
    : method === 'docker'
      ? { Method: method, Container: dedicated ? '' : docker, Dedicated: dedicated }
      : { Method: method, Distribution: wsl };
  if (ssh && showImport && preview)
    return (
      <SSHImport
        mode="host"
        preview={preview}
        onClose={onClose}
        back={() => setShowImport(false)}
        onSelected={(p) => {
          select(p);
          setNames((old) => ({ ...old, ssh: p.Label }));
          setShowImport(false);
          reload();
        }}
      />
    );
  const disabled = ssh
    ? (login === 'saved' && !profile) ||
      !host ||
      !user.trim() ||
      !port ||
      (login === 'key' ? !candidate : !credential && !password) ||
      !!(pin && !pin.Known && !confirmed)
    : !choices || (!dedicated && !selected);
  const nodeName = names[method]?.trim() || fallback;
  const nameField = (
    <TextField
      label={l('沙盒名称（可选）', 'Sandbox name (optional)')}
      value={names[method] ?? ''}
      onChange={(e) => setNames({ ...names, [method]: e.target.value })}
      maxLength={256}
      placeholder={fallback}
    />
  );
  async function submit() {
    if (ssh && !pin) {
      const current = revision.current;
      const result = await read<{ Fingerprint: string; Known: boolean }>('ssh-probe', { Target: target });
      if (current === revision.current) setPin(result);
      return;
    }
    if (ssh && !credential) {
      const saved = await change<Profile>(
        'ssh-save',
        candidate
          ? { Name: candidate.File, ...keyPayload(candidate, keyInput) }
          : { Name: user + '@' + host, Password: password, Remember: remember, Target: target },
        await auth.verify('credential.put'),
        credentialKey,
      );
      target.CredentialID = saved.CredentialID;
      setCredentialKey(mutationKey());
      setKeyInput(blankKey);
      setProfile(saved);
      setLogin('saved');
      setPassword('');
      reload();
    }
    const result = await change<Operation>(
      'install',
      { Name: nodeName, Target: target, InstallDependencies: ssh && deps },
      await auth.verify('credential.put'),
      key,
    );
    setOp(result);
  }
  return (
    <>
      <ConnectionDialog
        title={title}
        back={back}
        onClose={onClose}
        submit={submit}
        disabled={disabled}
        label={
          ssh && !pin
            ? l('检查主机', 'Check host')
            : dedicated
              ? l('创建并安装', 'Create and install')
              : l('连接并安装', 'Connect and install')
        }
      >
        {ssh ? (
          <>
            {preview && preview.Hosts.length > 0 && (
              <>
                <div className="sandbox-methods">
                  <button type="button" onClick={() => setShowImport(true)}>
                    <Server size={20} />
                    <span>
                      <strong>{l('从 SSH 配置导入', 'Import SSH configuration')}</strong>
                      <small>
                        {l('使用 Molr 所在主机的配置', 'Use settings from the Molr host')} · {preview.Machine}
                      </small>
                    </span>
                    <ChevronRight size={16} />
                  </button>
                </div>
                <div className="sandbox-manual">{l('或手动填写', 'Or enter manually')}</div>
              </>
            )}
            <div className="sandbox-address">
              <TextField
                label={l('主机地址', 'Host')}
                value={host}
                onChange={(e) => {
                  setHost(e.target.value.trim());
                  resetPin();
                }}
                placeholder={l('IP 地址或域名', 'IP address or domain')}
                required
              />
              <TextField
                label={l('端口', 'Port')}
                type="number"
                min={1}
                max={65535}
                value={port}
                onChange={(e) => {
                  setPort(e.target.value);
                  resetPin();
                }}
                required
              />
            </div>
            <TextField
              label={l('登录账号', 'Login user')}
              value={user}
              onChange={(e) => {
                setUser(e.target.value);
                resetPin();
              }}
              required
            />
            <SegmentedControl
              label={l('登录方式', 'Sign-in method')}
              value={login}
              onValueChange={setLogin}
              options={[
                { value: 'password', label: l('密码', 'Password') },
                { value: 'key', label: l('SSH 密钥', 'SSH key') },
                { value: 'saved', label: l('已保存凭证', 'Saved') },
              ]}
            />

            {login === 'key' &&
              (preview?.Keys.length ? (
                <>
                  <p className="muted">
                    {preview.Account}@{preview.Machine} · ~/.ssh/
                  </p>
                  <KeyFields input={keyInput} keys={preview.Keys} onChange={setKeyInput} />
                </>
              ) : failed || preview ? (
                <Alert
                  tone="neutral"
                  title={
                    failed
                      ? l('无法读取 Molr 服务账号的 ~/.ssh/', 'Cannot read ~/.ssh/ on the Molr host')
                      : l(
                          'Molr 服务账号的 ~/.ssh/ 中没有可用密钥',
                          'No keys found in the Molr service account’s ~/.ssh/',
                        )
                  }
                >
                  <Button
                    variant="secondary"
                    onClick={() => {
                      setKeyInput(blankKey);
                      retryPreview();
                    }}
                  >
                    {l('重新检测', 'Retry')}
                  </Button>
                </Alert>
              ) : (
                <Loading />
              ))}
            {login === 'saved' && (
              <Select
                label={l('SSH 凭证', 'SSH credential')}
                value={profile?.ID ?? ''}
                options={[
                  { value: '', label: l('选择凭证', 'Select credential') },
                  ...(options?.Profiles ?? []).map((p) => ({ value: p.ID, label: p.Label })),
                ]}
                onValueChange={(id) => {
                  const p = options?.Profiles?.find((v) => v.ID === id);
                  if (p) select(p);
                  else setProfile(undefined);
                }}
              />
            )}
            {login === 'saved' && !profile && !options?.Profiles?.length && (
              <p className="muted">
                {l(
                  '暂无凭证，请使用密码或导入 SSH 配置。',
                  'No credentials yet. Use a password or import SSH settings.',
                )}
              </p>
            )}
            {login === 'password' && (
              <>
                <SecretField
                  name="sandbox-ssh-password"
                  label={l('SSH 登录密码', 'SSH login password')}
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  required
                />
                <Checkbox
                  label={l('加密保存登录密码以便自动重连', 'Save encrypted password for reconnection')}
                  checked={remember}
                  onChange={(e) => setRemember(e.target.checked)}
                />
              </>
            )}
            <details>
              <summary>{l('更多设置', 'More settings')}</summary>
              <div className="editor">
                {nameField}
                <Checkbox
                  label={l(
                    '允许补齐缺少的 Linux 系统依赖',
                    'Allow installation of missing Linux dependencies',
                  )}
                  checked={deps}
                  onChange={(e) => setDeps(e.target.checked)}
                />
              </div>
            </details>
            {pin && (
              <div ref={identity}>
                <Alert
                  tone={pin.Known ? 'positive' : 'warning'}
                  title={
                    pin.Known
                      ? l('已验证 SSH 主机身份', 'SSH host verified')
                      : l('请向服务器管理员核对指纹', 'Check this fingerprint with the server administrator')
                  }
                >
                  {pin.Known ? (
                    <details>
                      <summary>{l('查看指纹', 'Show fingerprint')}</summary>
                      <div className="sandbox-fingerprint">
                        <code>{pin.Fingerprint}</code>
                        <ChatCopyButton text={pin.Fingerprint} label={l('复制指纹', 'Copy fingerprint')} />
                      </div>
                    </details>
                  ) : (
                    <>
                      <div className="sandbox-fingerprint">
                        <code>{pin.Fingerprint}</code>
                        <ChatCopyButton text={pin.Fingerprint} label={l('复制指纹', 'Copy fingerprint')} />
                      </div>
                      <Checkbox
                        label={l('已核对这台主机的指纹', 'I verified this host fingerprint')}
                        checked={confirmed}
                        onChange={(e) => setConfirmed(e.target.checked)}
                      />
                    </>
                  )}
                </Alert>
              </div>
            )}
          </>
        ) : (
          <>
            {machine}
            {discoveryError || (!choices?.length && method === 'wsl' && choices) ? (
              <Alert
                tone="warning"
                title={
                  discoveryError
                    ? l('无法获取可用环境', 'Could not load targets')
                    : l('没有可用的 WSL 发行版', 'No WSL distributions available')
                }
              >
                <Button
                  variant="secondary"
                  onClick={() => {
                    setChoices(undefined);
                    setDiscoveryError(undefined);
                    retry((v) => v + 1);
                  }}
                >
                  {l('重新检测', 'Retry')}
                </Button>
              </Alert>
            ) : !choices ? (
              <Loading />
            ) : (
              <>
                {method === 'docker' && (
                  <RadioGroup
                    label={l('容器', 'Container')}
                    value={dedicated ? 'new' : 'existing'}
                    onValueChange={(v) => setDocker(v === 'new' ? 'new' : choices[0].ID)}
                    options={[
                      {
                        value: 'new',
                        label: l('创建专用容器（推荐）', 'Create a dedicated container (recommended)'),
                        description: l(
                          '自动创建容器并安装沙盒',
                          'Create the container and install the sandbox',
                        ),
                      },
                      {
                        value: 'existing',
                        label: l('使用已有容器', 'Use an existing container'),
                        disabled: !choices.length,
                        description: choices.length
                          ? l('在所选容器中安装沙盒', 'Install the sandbox in the selected container')
                          : l('没有可用容器', 'No containers available'),
                      },
                    ]}
                  />
                )}
                {!dedicated && (
                  <Select
                    label={
                      method === 'docker'
                        ? l('已有容器', 'Existing container')
                        : l('WSL 发行版', 'WSL distribution')
                    }
                    value={choice}
                    onValueChange={method === 'docker' ? setDocker : setWsl}
                    options={choices.map((v) => ({ value: v.ID, label: v.Name }))}
                  />
                )}
                {nameField}
              </>
            )}
          </>
        )}
      </ConnectionDialog>
      {auth.dialog}
    </>
  );
}
function InstallResult({
  connectExisting,
  initial,
  id,
  finish,
  dependencies,
}: {
  connectExisting: () => void;
  initial?: Operation;
  id: string;
  finish: (id: string, maintenance?: boolean) => void;
  dependencies: boolean;
}) {
  const l = useLabels(),
    auth = useReauthentication(),
    action = useAction();
  const { locale, t } = useCopy();
  const [op, setOp] = useState(initial),
    [error, setError] = useState<unknown>();
  const [node, setNode] = useState<SandboxView>();
  const running = op?.State === 'running',
    success = !op || op.State === 'done';
  const { invalidateTopics } = useData();
  useEffect(() => {
    if (op?.State === 'done') invalidateTopics(['resources']);
  }, [op?.ID, op?.State, invalidateTopics]);
  useEffect(() => {
    if (error) return;
    const c = new AbortController();
    const request =
      op && running
        ? api
            .read<Operation>(
              '/api/sandboxes/maintenance/wait',
              { ID: op.ID, Sequence: op.Sequence },
              c.signal,
            )
            .then((next) => {
              if (!c.signal.aborted) setOp(next);
            })
        : read<{ Node: SandboxView }>('inspect', { ID: id }, c.signal).then(({ Node }) => {
            if (!c.signal.aborted) setNode(Node);
          });
    request.catch((e) => {
      if (!c.signal.aborted) setError(e);
    });
    return () => c.abort();
  }, [op, error, id]);
  useErrorToast(error || action.error);
  const manual = op?.ErrorReason === 'sandbox_manual_install';
  const close = () => finish(id);
  const title = running
    ? l('正在安装沙盒', 'Installing sandbox')
    : success
      ? l('沙盒已连接', 'Sandbox connected')
      : op?.State === 'interrupted'
        ? l('安装已中断', 'Installation interrupted')
        : l('安装失败', 'Installation failed');
  return (
    <>
      <Dialog
        open
        title={title}
        dismissible={!action.busy}
        onOpenChange={(open) => {
          if (!open && !action.busy) close();
        }}
        footer={
          manual ? <Button onClick={connectExisting}>{l('已部署的沙盒', 'Existing sandbox')}</Button> : <>
            {!success && !running && (
              <Button variant="secondary" disabled={action.busy} onClick={() => finish(id, true)}>
                {l('修改配置', 'Manage settings')}
              </Button>
            )}
            {error ? (
              <Button onClick={() => setError(undefined)}>{l('重新获取状态', 'Refresh status')}</Button>
            ) : running || success ? (
              <Button onClick={close}>
                {running ? l('后台运行', 'Run in background') : l('查看沙盒', 'View sandbox')}
              </Button>
            ) : (
              <Button
                disabled={!node}
                loading={action.busy}
                onClick={() =>
                  void action.run(
                    async () => {
                      const proof = await auth.verify('credential.put');
                      const next = await change<Operation>(
                        'resume',
                        { ID: id, InstallDependencies: dependencies },
                        proof,
                        mutationKey(),
                        node!.Version,
                      );
                      setNode(undefined);
                      setOp(next);
                    },
                    undefined,
                    false,
                  )
                }
              >
                {l('重试', 'Retry')}
              </Button>
            )}
          </>
        }
      >
        <div className="editor" role="status">
          {running && op ? (
            <>
              <p>{stages[op.Stage]?.[locale === 'zh' ? 0 : 1] ?? op.Stage}</p>
              <p className="muted">
                {l('可在「服务端维护」中查看进度。', 'Check progress under Server maintenance.')}
              </p>
            </>
          ) : success ? (
            <>
              {node && (
                <>
                  <strong>
                    {node.Name} · {node.Info.Capabilities.OS}
                  </strong>
                  <CapabilitySummary info={node.Info} />
                </>
              )}
              <p>
                {l(
                  '可在沙盒详情中添加资源并授权给助理。',
                  'Add resources and grant assistant access in sandbox details.',
                )}
              </p>
            </>
          ) : (
            <Alert tone="danger" title={manual ? t.errorReasons.sandbox_manual_install : op?.Error || title} />
          )}
        </div>
      </Dialog>
      {auth.dialog}
    </>
  );
}
type HostConfig = Preview['Hosts'][number];
type KeyInput = { file: string; pass: string; remember: boolean };
const blankKey: KeyInput = { file: '', pass: '', remember: false };

function useSSHPreview(active: boolean) {
  const [preview, setPreview] = useState<Preview>();
  const [failed, setFailed] = useState(false);
  const [attempt, retry] = useState(0);
  useEffect(() => {
    if (!active) return;
    const controller = new AbortController();
    setFailed(false);
    setPreview(undefined);
    read<Preview>('ssh-preview', {}, controller.signal)
      .then((result) => {
        if (!controller.signal.aborted) setPreview(result);
      })
      .catch(() => {
        if (!controller.signal.aborted) setFailed(true);
      });
    return () => controller.abort();
  }, [active, attempt]);
  return { preview, failed, retry: () => retry((x) => x + 1) };
}
function selectedKey(keys: Candidate[], input: KeyInput) {
  return keys.find((k) => k.File === input.file) ?? (keys.length === 1 ? keys[0] : undefined);
}
function keyPayload(key: Candidate, input: KeyInput) {
  return {
    File: key.File,
    Revision: key.Revision,
    Passphrase: input.pass,
    Remember: !!input.pass && input.remember,
  };
}
function KeyFields({
  keys,
  input,
  onChange,
}: {
  keys: Candidate[];
  input: KeyInput;
  onChange: (input: KeyInput) => void;
}) {
  const l = useLabels(),
    key = selectedKey(keys, input);
  return (
    <>
      <Select
        searchable
        label={l('密钥文件', 'Key file')}
        value={key?.File ?? ''}
        onValueChange={(file) => onChange({ ...blankKey, file })}
        options={keys.map((k) => ({ value: k.File, label: k.File, description: k.Fingerprint }))}
      />
      {key && (
        <>
          {key.Fingerprint && <code>{key.Fingerprint}</code>}
          <SecretField
            name="ssh-import-passphrase"
            label={l('密钥口令（可选）', 'Key passphrase (optional)')}
            value={input.pass}
            onChange={(e) =>
              onChange({ ...input, pass: e.target.value, remember: !!e.target.value && input.remember })
            }
          />
          {input.pass && (
            <Checkbox
              label={l('加密保存口令以便自动重连', 'Save encrypted passphrase for reconnection')}
              checked={input.remember}
              onChange={(e) => onChange({ ...input, remember: e.target.checked })}
            />
          )}
        </>
      )}
    </>
  );
}

function SSHImport({
  mode,
  preview,
  onClose,
  back,
  onSelected,
}: {
  mode: 'host' | 'key';
  preview: Preview;
  onClose: () => void;
  back: () => void;
  onSelected: (p: Profile) => void;
}) {
  const l = useLabels(),
    auth = useReauthentication();
  const [query, setQuery] = useState(''),
    [source, setSource] = useState<HostConfig>(),
    [input, setInput] = useState(blankKey);
  const keys = source
    ? source.Identities.flatMap((file) => preview.Keys.filter((k) => k.File === file))
    : preview.Keys;
  const key = selectedKey(keys, input);
  const list = mode === 'host' && !source;
  const hosts = preview.Hosts.filter((h) =>
    [h.Alias, h.User + '@' + h.Host + ':' + h.Port].some((s) =>
      s.toLowerCase().includes(query.trim().toLowerCase()),
    ),
  );
  const title =
    mode === 'host' ? l('从 SSH 配置导入', 'Import SSH configuration') : l('导入 SSH 密钥', 'Import SSH key');
  async function submit() {
    const result = await change<Profile>(
      'ssh-save',
      {
        Name: source?.Alias ?? key?.File,
        ...(key && keyPayload(key, input)),
        ...(source && { Target: { Host: source.Host, User: source.User, Port: source.Port } }),
      },
      await auth.verify('credential.put'),
      mutationKey(),
    );
    onSelected(result);
  }
  return (
    <>
      <ConnectionDialog
        title={title}
        back={
          source
            ? () => {
                setSource(undefined);
                setInput(blankKey);
              }
            : back
        }
        onClose={onClose}
        submit={list ? undefined : submit}
        disabled={!key && (!source || !!keys.length)}
        label={l('确认导入', 'Confirm import')}
      >
        <p className="muted">
          {preview.Account}@{preview.Machine} · ~/.ssh/{list ? 'config' : ''}
        </p>
        {list ? (
          <>
            <SearchField
              label={l('搜索主机', 'Search hosts')}
              hideLabel
              placeholder={l('搜索别名、地址或账号', 'Search alias, address or user')}
              value={query}
              onValueChange={setQuery}
            />
            <div className="sandbox-methods">
              {hosts.map((h) => (
                <button key={h.Alias} type="button" disabled={!!h.Problem} onClick={() => setSource(h)}>
                  <Server size={19} />
                  <span>
                    <strong>{h.Alias}</strong>
                    <small>
                      {h.User}@{h.Host}:{h.Port}
                    </small>
                    <small>
                      {h.Problem
                        ? l('暂不支持的配置项', 'Unsupported directive') + ' · ' + h.Problem
                        : h.Identities.join(', ') || l('未指定密钥', 'No key specified')}
                    </small>
                  </span>
                  {!h.Problem && <ChevronRight size={16} />}
                </button>
              ))}
            </div>
            {!hosts.length && <p className="muted">{l('没有匹配的主机', 'No matching hosts')}</p>}
          </>
        ) : (
          <>
            {source && (
              <div>
                <strong>{source.Alias}</strong>
                <p>
                  {source.User}@{source.Host}:{source.Port}
                </p>
              </div>
            )}
            {keys.length ? (
              <KeyFields keys={keys} input={input} onChange={setInput} />
            ) : (
              <p className="muted">
                {source?.Identities.length
                  ? l(
                      '找不到关联密钥，仅导入主机信息。',
                      'Linked key unavailable. Only host details will be imported.',
                    )
                  : l(
                      '未指定密钥，仅导入主机信息。',
                      'No key specified. Only host details will be imported.',
                    )}
              </p>
            )}
          </>
        )}
      </ConnectionDialog>
      {auth.dialog}
    </>
  );
}

export function SSHCredentials({ onClose }: { onClose: () => void }) {
  const l = useLabels(),
    auth = useReauthentication(),
    a = useAction(),
    { options, reload } = useNodeOptions();
  const [mode, setMode] = useState<'host' | 'key'>(),
    [label, setLabel] = useState(''),
    [selected, setSelected] = useState('');
  const { preview, failed, retry } = useSSHPreview(true);
  const [deleting, setDeleting] = useState<Profile>(),
    [error, setError] = useState<unknown>(),
    [refs, setRefs] = useState<string[]>([]);
  const saved = options?.Profiles?.find((v) => v.ID === selected);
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
  if (mode && preview)
    return (
      <SSHImport
        mode={mode}
        preview={preview}
        onClose={onClose}
        back={() => setMode(undefined)}
        onSelected={(p) => {
          setSelected(p.ID);
          setLabel(p.Label);
          setMode(undefined);
          reload();
        }}
      />
    );
  const content = (
    <div className="editor">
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
          <TextField label={l('名称', 'Name')} value={label} onChange={(e) => setLabel(e.target.value)} />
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
      {preview && preview.Hosts.length > 0 && (
        <Button variant="secondary" onClick={() => setMode('host')}>
          {l('从 SSH 配置导入', 'Import SSH configuration')}
        </Button>
      )}
      {preview && preview.Keys.length > 0 && (
        <Button variant="secondary" onClick={() => setMode('key')}>
          {l('导入 SSH 密钥', 'Import SSH key')}
        </Button>
      )}
      {failed || (preview && !preview.Hosts.length && !preview.Keys.length) ? (
        <Alert tone="neutral" title={l('未找到可导入的 SSH 配置或密钥', 'No SSH settings or keys available')}>
          <Button variant="secondary" onClick={retry}>
            {l('重新检测', 'Retry')}
          </Button>
        </Alert>
      ) : (
        !preview && <Loading />
      )}
    </div>
  );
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
        {content}{' '}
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
