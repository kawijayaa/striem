import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Page } from '@playwright/test';

// WCAG 2.1 AA violations in the current state.
async function violations(page: Page): Promise<string[]> {
  await page.waitForTimeout(300);
  const results = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa']).analyze();
  return results.violations.flatMap(v => v.nodes.map(n => `${v.id}: ${n.target.join(' ')}`));
}

for (const scheme of ['dark', 'light'] as const) {
  test(`every state meets WCAG 2.1 AA in ${scheme}`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.goto('/');
    await expect(page.locator('.status .smsg')).toHaveText(/^3 rows ·/);
    expect(await violations(page), 'results').toEqual([]);
    await page.locator('.grow[data-r="0"] .gcell').first().click();
    expect(await violations(page), 'inspector').toEqual([]);
    await page.keyboard.press('Control+k');
    expect(await violations(page), 'palette').toEqual([]);
    await page.keyboard.press('Escape');
    await page.locator('.toolbar .range').click();
    await expect(page.getByRole('menu')).toBeVisible();
    expect(await violations(page), 'time menu').toEqual([]);
    await page.keyboard.press('Escape');
    await page.getByRole('tab', { name: 'Queries' }).click();
    expect(await violations(page), 'queries tab').toEqual([]);
    await page.getByRole('tab', { name: 'Schema' }).click();
    await page.locator('.top .task').click();
    expect(await violations(page), 'tasks').toEqual([]);
    await page.keyboard.press('Escape');
    await page.locator('.cm-content').click();
    await page.keyboard.press('Control+End');
    await page.keyboard.type('\n| where ');
    await page.keyboard.press('Control+Space');
    await expect(page.locator('.complete')).toBeVisible();
    expect(await violations(page), 'completion').toEqual([]);
  });
}
