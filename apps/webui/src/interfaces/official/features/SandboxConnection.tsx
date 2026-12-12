import { useId, useRef, useState, type ReactNode } from 'react';
import { ArrowLeft } from 'lucide-react';
import { Alert, Badge, Button, Dialog, IconButton, SecretField, TextField } from '@molr/ui';
import { api, mutationKey, type SandboxDiagnostic, type SandboxInfo, type SandboxView } from '@molr/sdk';
import { sandboxComputeState } from '../../../sandbox-types';
import { useErrorToast } from '../../../error-toasts';
import { useCopy } from '../../../state';
import { useSandboxCopy } from '../../../sandbox-copy';
import { useReauthentication } from '../components/ReauthenticationDialog';
import { useAction } from '../components/common';

export function connectionError(copy: ReturnType<typeof useSandboxCopy>, reason?: string) {
  return (
    copy.connectionErrors[reason as keyof typeof copy.connectionErrors] ??
    copy.connectionErrors.sandbox_unreachable
  );
}

export function ConnectionDialog({
  title,
  back,
  onClose,
  submit,
  label,
  disabled,
  children,
}: {
  title: string;
  back?: () => void;
  onClose: () => void;
  submit?: () => Promise<void>;
  label?: string;
  disabled?: boolean;
  children: ReactNode;
}) {
  const { locale, t } = useCopy(),
    action = useAction(),
    id = useId();
  useErrorToast(action.error);
  return (
    <Dialog
      open
      title={title}
      className="sandbox-wizard"
      dismissible={!action.busy}
      onOpenChange={(open) => {
        if (!open && !action.busy) onClose();
      }}
      headerContent={
        back && (
          <div className="sandbox-back">
            <IconButton label={locale === 'zh' ? '返回' : 'Back'} disabled={action.busy} onClick={back}>
              <ArrowLeft size={18} />
            </IconButton>
            {title}
          </div>
        )
      }
      footer={
        submit && (
          <>
            <Button variant="secondary" disabled={action.busy} onClick={onClose}>
              {t.cancel}
            </Button>
            <Button type="submit" form={id} disabled={disabled} loading={action.busy}>
              {label}
            </Button>
          </>
        )
      }
    >
      <form
        id={id}
        className="editor"
        key={title}
        onSubmit={(e) => {
          e.preventDefault();
          if (e.currentTarget !== e.target) return;
          if (submit && !disabled) void action.run(submit, undefined, false);
        }}
      >
        {children}
      </form>
    </Dialog>
  );
}

export function useHttpsConnection(onConnected: (id: string) => void, sandbox?: SandboxView) {
  const { t, locale } = useCopy(),
    copy = useSandboxCopy(),
    verification = useReauthentication(),
    zh = locale === 'zh';
  const [name, setName] = useState<string>(),
    [endpoint, setEndpoint] = useState(sandbox?.Endpoint ?? ''),
    [code, setCode] = useState('');
  const [diagnostic, setDiagnostic] = useState<SandboxDiagnostic>(),
    [show, setShow] = useState(true);
  const revision = useRef(0),
    [key] = useState(mutationKey);
  function invalidate() {
    revision.current++;
    setDiagnostic(undefined);
  }
  const error = (field: string) =>
    diagnostic && !diagnostic.Connected && diagnostic.Field === field
      ? connectionError(copy, diagnostic.Reason)
      : undefined;
  const info = diagnostic?.Connected && diagnostic.Info;
  const defaultName = URL.canParse(endpoint) ? new URL(endpoint).hostname : '';
  const displayName = name ?? defaultName;
  const ready = diagnostic?.Connected;
  return {
    label: ready ? (sandbox ? t.save : zh ? '确认连接' : 'Confirm connection') : copy.test,
    disabled: !endpoint.trim() || !code.trim() || (!sandbox && !displayName.trim()),
    submit: async () => {
      const parameters = { Endpoint: endpoint.trim(), ConnectionCode: code.trim() };
      if (!ready) {
        const current = revision.current;
        const result = await api.post<SandboxDiagnostic>('/api/sandboxes/test', parameters);
        if (current === revision.current) {
          setDiagnostic(result);
          setShow(true);
        }
        return;
      }
      const proof = await verification.verify('credential.put');
      const result = await api.post<SandboxView>('/api/sandboxes/connect', {
        ID: sandbox?.ID,
        Name: sandbox?.Name ?? displayName.trim(),
        ...parameters,
        Verification: proof,
        Mutation: { IdempotencyKey: key, ExpectedVersion: sandbox?.Version ?? 0 },
      });
      onConnected(result.ID);
    },
    children: (
      <>
        <TextField
          label={copy.endpoint}
          error={error('Endpoint')}
          value={endpoint}
          onChange={(e) => {
            invalidate();
            setEndpoint(e.target.value);
          }}
          type="url"
          required
          placeholder="https://sandbox.example.com:8443"
          disabled={!!sandbox}
        />
        <SecretField
          name={`sandbox-${sandbox?.ID ?? 'new'}-connection-code`}
          label={copy.connectionCode}
          error={error('ConnectionCode')}
          value={code}
          onChange={(e) => {
            invalidate();
            setCode(e.target.value);
          }}
          required
          maxLength={8192}
        />
        <details>
          <summary>{zh ? '如何获取连接码？' : 'How do I get a connection code?'}</summary>
          <p className="muted">
            {zh
              ? '请沙盒管理员在服务器上运行 molr connection-code 导出连接码，并单独提供 HTTPS 地址。连接码包含访问令牌，请妥善保管。'
              : 'Ask the sandbox administrator to run molr connection-code on the server and provide the HTTPS address separately. Keep the code private as it contains an access token.'}
          </p>
        </details>
        {!sandbox && (
          <TextField
            label={t.name}
            value={displayName}
            onChange={(e) => setName(e.target.value)}
            required
            maxLength={256}
          />
        )}
        {diagnostic &&
          show &&
          (info ? (
            <Alert tone="positive" title={copy.testSuccess} onDismiss={() => setShow(false)}>
              <Badge>{info.Capabilities.OS}</Badge>
              <CapabilitySummary info={info} />
            </Alert>
          ) : (
            !ready &&
            !error('Endpoint') &&
            !error('ConnectionCode') && (
              <Alert
                tone="danger"
                title={connectionError(copy, diagnostic.Reason)}
                onDismiss={() => setShow(false)}
              />
            )
          ))}
        {ready && !show && (
          <Button variant="ghost" onClick={() => setShow(true)}>
            {zh ? '查看测试结果' : 'Show test results'}
          </Button>
        )}
        {verification.dialog}
      </>
    ),
  };
}

export function SandboxConnection({
  sandbox,
  onClose,
  onConnected,
}: {
  sandbox?: SandboxView;
  onClose: () => void;
  onConnected: (id: string) => void;
}) {
  const copy = useSandboxCopy();
  const form = useHttpsConnection((id) => {
    onConnected(id);
    onClose();
  }, sandbox);
  return <ConnectionDialog title={sandbox ? copy.credentials : copy.connect} onClose={onClose} {...form} />;
}
export function CapabilitySummary({ info }: { info: SandboxInfo }) {
  const copy = useSandboxCopy();
  return (
    <div className="sandbox-status">
      <Badge tone={info.Enabled && info.Storage ? 'positive' : 'warning'}>
        {info.Enabled && info.Storage ? copy.storageReady : copy.storageUnavailable}
      </Badge>
      <Badge tone={sandboxComputeState(info) === 'ready' ? 'positive' : 'warning'}>
        {copy.computeStates[sandboxComputeState(info)]}
      </Badge>
      {info.Enabled && info.Capabilities.FullAccess && <Badge>{copy.fullAccessAvailable}</Badge>}
    </div>
  );
}
