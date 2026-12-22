import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Page } from '@playwright/test';

const key = 'browser-test-access-key';
const shared = 'q=' + Buffer.from(JSON.stringify({ q: 'print shared = 1' })).toString('base64url');

test.use({ baseURL: 'http://127.0.0.1:18092' });

async function expectWorkspace(page: Page): Promise<void> {
  await expect(page.locator('.top .name')).toHaveText('Browser test');
  expect(new URL(page.url()).pathname).toBe('/');
  expect(page.url()).not.toContain(key);
}

test('signs in with the key, after a wrong one', async ({ page }) => {
  await page.goto('/');
  const field = page.getByLabel('Access key');
  // The icon loads without the key.
  await expect.poll(() => page.locator('h1 img').evaluate((i: HTMLImageElement) => i.naturalWidth)).toBeGreaterThan(0);
  await expect(field).toBeFocused();
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  await field.fill('not-the-key');
  await page.keyboard.press('Enter');
  await expect(page.getByRole('alert')).toHaveText('That key is not right.');
  await field.fill(key);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expectWorkspace(page);
  await page.reload();
  await expectWorkspace(page);
});

for (const link of [`/#key=${key}`, `/?key=${key}`]) {
  test(`the link ${link.slice(0, 5)} signs in`, async ({ page }) => {
    await page.goto(link);
    await expectWorkspace(page);
  });
}

test('a shared query survives signing in', async ({ page }) => {
  await page.goto('/#' + shared);
  await page.getByLabel('Access key').fill(key);
  await page.keyboard.press('Enter');
  await expectWorkspace(page);
  await expect(page.locator('.cm-line').last()).toHaveText('print shared = 1');
});
