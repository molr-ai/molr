import { test, expect } from '@playwright/test';

test('sandbox uses a sidebar on tablet and list/detail navigation on phones', async ({ page }, info) => {
  await page.goto('/#/resources');
  await page.getByLabel('Username', { exact: true }).fill('owner');
  await page.getByLabel('Password', { exact: true }).fill('webui-e2e-password-2026!');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('tab', { name: 'Sandboxes', exact: true }).click();
  const sidebar = page.locator('.sandbox-sidebar'), detail = page.locator('.sandbox-detail'), entry = page.locator('.sandbox-item').first();
  await expect(sidebar).toBeVisible();
  await expect(page.locator('.sandbox-mobile-switch')).toHaveCount(0);
  if (info.project.name === 'mobile') {
    await expect(detail).toBeHidden();
    await expect(sidebar.getByRole('button', { name: 'Connect sandbox', exact: true })).toHaveCount(0);
    expect(await entry.locator('strong').evaluate(e => getComputedStyle(e).color)).toBe(await entry.evaluate(e => getComputedStyle(e).color));
    const workspace = (await page.locator('.sandbox-workspace').boundingBox())!, listPane = (await sidebar.boundingBox())!;
    expect(Math.abs(workspace.y + workspace.height - listPane.y - listPane.height)).toBeLessThanOrEqual(1);
    await entry.click();
    await expect(detail).toBeVisible();
    await expect(sidebar).toBeHidden();
    await expect(detail.getByRole('button', { name: 'Back', exact: true })).toHaveCount(0);
    await expect(page.locator('.resources-header').getByRole('button', { name: 'Back', exact: true })).toBeFocused();
    await expect(page).toHaveURL(/sandbox=local/);
    await page.goBack();
    await expect(sidebar).toBeVisible();
    await expect(entry).toBeFocused();
    await page.goForward();
    await expect(detail).toBeVisible();
    await page.reload();
    await expect(detail).toBeVisible();
    await page.locator('.resources-header').getByRole('button', { name: 'Back', exact: true }).click();
    await expect(sidebar).toBeVisible();
    await entry.click();
  } else {
    await page.setViewportSize({ width: 900, height: 900 });
    await expect(sidebar).toBeVisible();
    await expect(detail).toBeVisible();
    const left = (await sidebar.boundingBox())!, right = (await detail.boundingBox())!;
    expect(right.x).toBeGreaterThanOrEqual(left.x + left.width);
  }
  const tabs = detail.locator(':scope > .ui-tabs > .ui-tabs__list');
  const section = detail.locator('.sandbox-section').first();
  await expect(section).toBeVisible();
  expect((await section.boundingBox())!.y - ((await tabs.boundingBox())!.y + (await tabs.boundingBox())!.height)).toBeLessThanOrEqual(22);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test('deleting a disconnected sandbox requires confirmation and returns to the list', async ({ page }) => {
  let deleted = false;
  await page.route(url => url.pathname === '/api/sandboxes', async route => {
    const response = await route.fetch();
    const nodes = await response.json();
    if (!deleted) nodes.push({ ...nodes[0], ID: 'sb_demo', Local: false, Name: 'Demo server', State: 'disconnected', Version: 3 });
    await route.fulfill({ response, json: nodes });
  });
  await page.route('**/api/sandboxes/sb_demo/resources', route => route.fulfill({ json: [] }));
  await page.route('**/api/sandboxes/delete', route => {
    expect(route.request().postDataJSON()).toMatchObject({ ID: 'sb_demo', Mutation: { ExpectedVersion: 3 } });
    deleted = true;
    return route.fulfill({ json: {} });
  });
  await page.goto('/#/resources');
  await page.getByLabel('Username', { exact: true }).fill('owner');
  await page.getByLabel('Password', { exact: true }).fill('webui-e2e-password-2026!');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('tab', { name: 'Sandboxes', exact: true }).click();
  const entry = page.locator('.sandbox-item').filter({ hasText: 'Demo server' });
  await entry.click();
  const open = async () => {
    await page.locator('.sandbox-heading-actions').getByRole('button', { name: 'More', exact: true }).click();
    await page.getByRole('menuitem', { name: 'Delete sandbox' }).click();
  };
  await open();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('Demo server');
  await expect(dialog).toContainText('remote service, files and data');
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(dialog).toBeHidden();
  expect(deleted).toBe(false);
  await open();
  await dialog.getByRole('button', { name: 'Confirm' }).click();
  await expect(page.locator('.sandbox-sidebar')).toBeVisible();
  await expect(entry).toHaveCount(0);
  await expect(page).not.toHaveURL(/sandbox=sb_demo/);
  expect(deleted).toBe(true);
  await page.goBack();
  await expect(page).not.toHaveURL(/sandbox=sb_demo/);
  await page.unrouteAll({ behavior: 'wait' });
});
