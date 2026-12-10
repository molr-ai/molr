import { expect, test } from '@playwright/test';
import { openSandboxConnection } from './sandbox-navigation';

test('sandbox connection methods use the Runtime host and import only selected SSH metadata', async ({
  page,
}) => {
  await page.route('**/api/sandboxes/management', async (route) => {
    const body = route.request().postDataJSON();
    if (body.Action === 'options')
      return route.fulfill({ json: { Machine: 'runtime-fixture', OS: 'linux', Profiles: [] } });
    if (body.Action === 'ssh-preview')
      return route.fulfill({
        json: {
          Machine: 'runtime-fixture',
          Account: 'fixture',
          Hosts: [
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
  const dialog = page.getByRole('dialog', { name: 'Connect sandbox', exact: true });
  await expect(dialog.getByText('Runtime host · runtime-fixture')).toBeVisible();
  const method = dialog.getByRole('combobox', { name: 'Connection method' });
  await expect(method).toHaveText('SSH');
  await method.click();
  await expect(page.getByRole('option', { name: 'WSL (local)' })).toHaveCount(0);
  await page.getByRole('option', { name: 'HTTPS address and connection code', exact: true }).click();
  await expect(dialog.getByLabel('Service URL', { exact: true })).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(dialog).toHaveCount(0);
  await openSandboxConnection(page);
  await expect(method).toHaveText('SSH');
  await expect(dialog.getByRole('button', { name: 'Connect and install' })).toBeDisabled();
  await dialog.getByRole('button', { name: 'Import from Runtime host' }).click();
  const credentials = page.getByRole('dialog', { name: 'SSH credentials' });
  await credentials.getByRole('combobox', { name: 'Host configuration' }).click();
  await page.getByRole('option', { name: /builder/ }).click();
  await expect(
    credentials.getByRole('paragraph').filter({ hasText: 'operator@node.example.test:2222' }),
  ).toBeVisible();
  await expect(credentials.getByRole('button', { name: 'Import selection' })).toBeEnabled();
  await page.keyboard.press('Escape');
  await expect(credentials).toHaveCount(0);
  await expect(dialog.getByRole('button', { name: 'Connect and install' })).toBeDisabled();
});
