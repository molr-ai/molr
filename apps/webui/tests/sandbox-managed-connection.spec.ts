import { expect, test } from '@playwright/test';
import { openSandboxConnection } from './sandbox-navigation';

test('sandbox connection methods use the Runtime host and import only selected SSH metadata', async ({
  page,
}) => {
  const profiles: { ID: string; CredentialID: string; Label: string }[] = [];
  await page.route('**/api/sandboxes/management', async (route) => {
    const body = route.request().postDataJSON();
    if (body.Action === 'ssh-save' && body.Name === 'other') {
      expect(body.Target).toEqual({ Host: 'other.example.test', Port: 22, User: 'guest' });
      expect(body.File).toBeUndefined();
      expect(body.Passphrase).toBeUndefined();
      const host = { ...body.Target, ID: 'other', CredentialID: '', Label: 'other' };
      profiles.push(host);
      return route.fulfill({ json: host });
    }
    if (body.Action === 'ssh-save') {
      expect(body.Target).toEqual({ Host: 'node.example.test', Port: 2222, User: 'operator' });
      expect(body.File).toBe('key');
      expect(body.Revision).toBe('first');
      const profile = { ...body.Target, ID: 'saved', CredentialID: 'secret', Label: body.Name };
      profiles.push(profile);
      return route.fulfill({ json: profile });
    }
    if (body.Action === 'ssh-probe')
      return route.fulfill({ json: { Known: false, Fingerprint: 'SHA256:fixture' } });
    if (body.Action === 'targets') return route.fulfill({ json: [] });
    if (body.Action === 'options')
      return route.fulfill({ json: { Machine: 'runtime-fixture', OS: 'linux', Profiles: profiles } });
    if (body.Action === 'ssh-preview')
      return route.fulfill({
        json: {
          Machine: 'runtime-fixture',
          Account: 'fixture',
          Hosts: [
            {
              Alias: 'other',
              Host: 'other.example.test',
              User: 'guest',
              Port: 22,
              Identities: [],
              Problem: '',
            },
            {
              Alias: 'unsupported',
              Host: 'unsupported.example.test',
              User: 'guest',
              Port: 22,
              Identities: [],
              Problem: 'ProxyJump',
            },
            {
              Alias: 'builder',
              Host: 'node.example.test',
              User: 'operator',
              Port: 2222,
              Identities: ['key'],
              Problem: '',
            },
          ],
          Keys: [{ File: 'key', Fingerprint: 'SHA256:fixture', Revision: 'first' }],
        },
      });
    return route.continue();
  });
  await page.goto('/#/resources');
  await page.getByLabel('Username', { exact: true }).fill('owner');
  await page.getByLabel('Password', { exact: true }).fill('webui-e2e-password-2026!');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('tab', { name: 'Sandboxes', exact: true }).click();
  await openSandboxConnection(page);
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText('Molr host · runtime-fixture')).toBeVisible();
  await expect(dialog.getByRole('button', { name: /WSL/ })).toHaveCount(0);
  await dialog.getByRole('button', { name: /Existing sandbox/ }).click();
  await dialog.getByLabel('Service URL', { exact: true }).fill('https://node.example.test:8443');
  await expect(dialog.getByLabel('Name', { exact: true })).toHaveValue('node.example.test');
  await dialog.getByRole('button', { name: 'Back' }).click();
  await dialog.getByRole('button', { name: /Remote server/ }).click();
  await dialog.getByLabel('Host', { exact: true }).fill('node.example.test');
  await dialog.getByLabel('Login user').fill('operator');
  await dialog.getByLabel('SSH login password', { exact: true }).fill('fixture');
  await dialog.getByRole('button', { name: 'Check host' }).click();
  await expect(dialog.getByRole('button', { name: 'Connect and install' })).toBeDisabled();
  await dialog.getByLabel('I verified this host fingerprint').check();
  await expect(dialog.getByRole('button', { name: 'Connect and install' })).toBeEnabled();
  await dialog.getByLabel('Port', { exact: true }).fill('2222');
  await expect(dialog.getByRole('button', { name: 'Check host' })).toBeEnabled();
  await dialog.getByRole('button', { name: 'Back' }).click();
  await dialog.getByRole('button', { name: /Docker container/ }).click();
  await expect(dialog.getByRole('button', { name: 'Create and install' })).toBeEnabled();
  await dialog.getByRole('button', { name: 'Back' }).click();
  await dialog.getByRole('button', { name: /Remote server/ }).click();
  await expect(dialog.getByLabel('Port', { exact: true })).toHaveValue('2222');
  await dialog.getByLabel('Host', { exact: true }).fill('manual.example.test');
  await dialog.getByRole('button', { name: /Import SSH configuration/ }).click();
  await expect(dialog).toHaveCount(1);
  await expect(dialog.getByRole('button', { name: /ProxyJump/ })).toBeDisabled();
  await dialog.getByRole('button', { name: /other.example/ }).click();
  await expect(dialog.getByRole('combobox', { name: 'Key file' })).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Confirm import' }).click();
  await expect(dialog.getByLabel('Login user')).toHaveValue('guest');
  await expect(dialog.getByLabel('SSH login password', { exact: true })).toHaveValue('');
  await expect(dialog.getByRole('button', { name: 'Check host' })).toBeDisabled();
  await dialog.getByRole('button', { name: /Import SSH configuration/ }).click();
  await dialog.getByRole('searchbox').fill('builder');
  await expect(dialog.getByRole('button', { name: /other.example/ })).toHaveCount(0);
  await dialog.getByRole('button', { name: /builder/ }).click();
  await expect(dialog.getByRole('combobox', { name: 'Key file' })).toHaveText('key');
  await dialog.getByRole('button', { name: 'Confirm import' }).click();
  await expect(dialog.getByLabel('Host', { exact: true })).toHaveValue('node.example.test');
  await expect(dialog.getByRole('radio', { name: 'Saved' })).toBeChecked();
  await dialog.getByText('More settings').click();
  await expect(dialog.getByLabel('Sandbox name (optional)')).toHaveValue('builder');
  await expect(dialog.getByRole('button', { name: 'Check host' })).toBeEnabled();
  await page.keyboard.press('Escape');
  await expect(dialog).toHaveCount(0);
});

for (const missing of [false, true]) test(missing ? 'missing matching sandbox directs users to an existing sandbox' : 'WSL installation follows events and retries the same node', async ({ page }) => {
  await page.goto('/#/resources');
  await page.getByLabel('Username', { exact: true }).fill('owner');
  await page.getByLabel('Password', { exact: true }).fill('webui-e2e-password-2026!');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('tab', { name: 'Sandboxes', exact: true }).click();
  const node = (await (await page.request.get('/api/sandboxes')).json())[0];
  const operation = { ID: 'job', NodeID: node.ID, State: 'running', Stage: 'checking', Sequence: 1 };
  const calls: string[] = [];
  const requiresVerification = !(
    await (await page.request.get('/api/auth/security')).json()
  ).UnprotectedPurposes.includes('credential.put');
  await page.route('**/api/sandboxes/management', async (route) => {
    const body = route.request().postDataJSON();
    switch (body.Action) {
      case 'options':
        return route.fulfill({ json: { OS: 'windows', Machine: 'fixture', Profiles: [] } });
      case 'targets':
        return route.fulfill({ json: [{ ID: 'ubuntu', Name: 'Ubuntu' }] });
      case 'install':
        expect(body.Target.Distribution).toBe('ubuntu');
        calls.push('install');
        return route.fulfill({ json: operation });
      case 'inspect':
        return route.fulfill({ json: { Node: node } });
      case 'resume':
        expect(body.ID).toBe(node.ID);
        expect(body.Mutation.ExpectedVersion).toBe(node.Version);
        calls.push('resume');
        return route.fulfill({ json: { ...operation, State: 'done' } });
      default:
        return route.continue();
    }
  });
  await page.route('**/api/sandboxes/maintenance/wait', (route) =>
    route.fulfill({ json: { ...operation, State: 'failed', Error: 'Fixture failure', ErrorReason: missing ? 'sandbox_manual_install' : undefined, Sequence: 2 } }),
  );
  await openSandboxConnection(page);
  await page.getByRole('button', { name: /WSL/ }).click();
  await expect(page.getByRole('combobox', { name: 'WSL distribution' })).toHaveText('Ubuntu');
  for (const label of ['Connect and install', 'Retry']) {
    await page.getByRole('button', { name: label, exact: true }).click();
    if (requiresVerification) {
      const auth = page.getByRole('dialog', { name: 'Verify identity' });
      await auth.getByLabel('Runtime sign-in password', { exact: true }).fill('webui-e2e-password-2026!');
      await auth.getByRole('button', { name: 'Verify', exact: true }).click();
    }
    if (missing) {
      const dialog = page.getByRole('dialog', { name: 'Installation failed' });
      await expect(dialog.getByText(/Install the sandbox manually/)).toBeVisible();
      await expect(dialog.getByRole('button', { name: 'Retry' })).toHaveCount(0);
      await dialog.getByRole('button', { name: 'Existing sandbox' }).click();
      await expect(page.getByLabel('Service URL', { exact: true })).toBeVisible();
      expect(calls).toEqual(['install']);
      return;
    }
    if (label === 'Connect and install') await expect(page.getByText('Fixture failure')).toBeVisible();
  }
  await expect(page.getByRole('dialog', { name: 'Sandbox connected' })).toBeVisible();
  await page.getByRole('button', { name: 'View sandbox' }).click();
  await expect(page.getByRole('dialog')).toHaveCount(0);
  expect(calls).toEqual(['install', 'resume']);
});

test('SSH key login preserves the manual destination and imports only the chosen key', async ({ page }) => {
  await page.goto('/#/resources');
  await page.getByLabel('Username', { exact: true }).fill('owner');
  await page.getByLabel('Password', { exact: true }).fill('webui-e2e-password-2026!');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('tab', { name: 'Sandboxes', exact: true }).click();
  const node = (await (await page.request.get('/api/sandboxes')).json())[0];
  let saved = false;
  await page.route('**/api/sandboxes/management', async (route) => {
    const body = route.request().postDataJSON();
    switch (body.Action) {
      case 'options':
        return route.fulfill({ json: { Machine: 'fixture', OS: 'linux', Profiles: [] } });
      case 'ssh-preview':
        return route.fulfill({
          json: {
            Machine: 'fixture',
            Account: 'fixture',
            Hosts: [],
            Keys: [{ File: 'my_key', Fingerprint: 'SHA256:example', Revision: 'v1' }],
          },
        });
      case 'ssh-probe':
        return route.fulfill({ json: { Known: true, Fingerprint: 'SHA256:host' } });
      case 'ssh-save':
        expect(body.Target).toBeUndefined();
        expect(body).toMatchObject({ File: 'my_key', Revision: 'v1', Name: 'my_key', Remember: false });
        saved = true;
        return route.fulfill({ json: { ID: 'key', CredentialID: 'credential', Label: 'my_key' } });
      case 'install':
        expect(body.Target).toMatchObject({
          Host: 'manual.example.test',
          User: 'manual',
          Port: 2223,
          CredentialID: 'credential',
        });
        return route.fulfill({ json: { ID: 'job', NodeID: node.ID, State: 'done' } });
      case 'inspect':
        return route.fulfill({ json: { Node: node } });
      default:
        return route.continue();
    }
  });
  await openSandboxConnection(page);
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('button', { name: /Remote server/ }).click();
  await dialog.getByLabel('Host', { exact: true }).fill('manual.example.test');
  await dialog.getByLabel('Port', { exact: true }).fill('2223');
  await dialog.getByLabel('Login user').fill('manual');
  await expect(dialog.locator('.segmented-control .radio-option__copy')).toHaveText(['Password', 'SSH key', 'Saved']);
  await expect(dialog.getByRole('radio', { name: 'Password' })).toBeChecked();
  await dialog.getByRole('radio', { name: 'SSH key' }).check();
  await expect(dialog.getByRole('combobox', { name: 'Key file' })).toHaveText('my_key');
  await expect(dialog.getByRole('button', { name: /Import SSH configuration/ })).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Check host' }).click();
  expect(saved).toBe(false);
  await dialog.getByRole('button', { name: 'Connect and install' }).click();
  await expect(page.getByRole('dialog', { name: 'Sandbox connected' })).toBeVisible();
  expect(saved).toBe(true);
});
