import { test, expect } from '../harness/fixtures';
import { seedInstance } from '../harness/seed';

/**
 * Verifies repeated in-place reloads load the configured UI without hanging
 * (regression coverage for Safari/WebKit reload freezes: #1306, #1402, #1453).
 */
test.describe('page reload', () => {
  test('repeated reloads settle on the sidebar without hanging', async ({ page, backrest }) => {
    await seedInstance(backrest);

    await page.goto(backrest.url);
    await expect(page.getByTestId('sidebar-add-repo')).toBeVisible();
    await expect(page.getByTestId('sidebar-add-plan')).toBeVisible();
    await expect(page.getByRole('dialog')).toHaveCount(0);

    for (let i = 0; i < 3; i++) {
      await page.reload();
      await expect(page.getByTestId('sidebar-add-repo')).toBeVisible();
      await expect(page.getByTestId('sidebar-add-plan')).toBeVisible();
      await expect(page.getByRole('dialog')).toHaveCount(0);
    }
  });
});
