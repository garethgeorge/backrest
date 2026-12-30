import { test, expect } from '../harness/fixtures';

/**
 * Full first-time user onboarding + backup + server restart E2E test.
 *
 * Uses ZERO RPC seeding (`seedInstance` / `seedRepo` / `seedPlan` are not used)
 * so every UI default — including AddRepoModal's default cron +
 * CLOCK_LAST_RUN_TIME prune/check policies and AddPlanModal's default hourly
 * cron schedule — is exercised end-to-end across first backup, process restart,
 * and a subsequent live config update.
 */
test.describe('first-run lifecycle and restart', () => {
  test('onboards with UI defaults, backs up, restarts cleanly, and applies live config edit', async ({
    page,
    backrest,
  }) => {
    const dataPath = await backrest.makeTestData({
      'hello.txt': 'hello restart world',
    });

    // 1. Complete first-run Settings modal through the UI.
    await page.goto(backrest.url);
    const settingsDialog = page.getByRole('dialog');
    await expect(settingsDialog).toBeVisible();

    const instanceId = settingsDialog.getByTestId('settings-instance-id');
    await expect(instanceId).toBeEditable();
    await instanceId.fill('e2e-first-run');

    const disableAuthCheckbox = settingsDialog
      .getByTestId('settings-disable-auth')
      .locator('input[type="checkbox"]');
    await expect(disableAuthCheckbox).toBeChecked();

    const settingsSubmit = settingsDialog.getByTestId('settings-submit');
    await expect(settingsSubmit).toBeEnabled();
    await settingsSubmit.click();

    await expect(instanceId).toBeDisabled();
    await expect(settingsSubmit).toBeDisabled();
    await settingsDialog.getByRole('button', { name: 'Cancel', exact: true }).click();

    await expect(page.getByTestId('sidebar-add-repo')).toBeVisible();
    await expect(page.getByTestId('sidebar-add-plan')).toBeVisible();
    await expect(page.getByRole('dialog')).toHaveCount(0);

    // 2. Add repository using UI defaults (staggered prune 0 3 * * 0 / check 0 5 1 * * + CLOCK_LAST_RUN_TIME).
    await page.getByTestId('sidebar-add-repo').click();
    const repoDialog = page.getByRole('dialog');
    await expect(repoDialog).toBeVisible();

    await repoDialog.getByTestId('add-repo-name').fill('default-repo');
    await repoDialog.getByTestId('add-repo-uri').fill(backrest.repoPath('default-repo'));
    // Refocus name field to dismiss URI autocomplete without triggering Escape close.
    await repoDialog.getByTestId('add-repo-name').click();
    await repoDialog.getByTestId('add-repo-password').fill('test-password-12345');
    await repoDialog.getByTestId('add-repo-submit').click();

    await expect(page.getByTestId('sidebar-item-repo-default-repo')).toBeVisible({
      timeout: 30_000,
    });
    await expect(page.getByRole('dialog')).toHaveCount(0);

    // 3. Add backup plan using UI defaults (every-4h cron + time-bucketed retention).
    await page.getByTestId('sidebar-add-plan').click();
    const planDialog = page.getByRole('dialog');
    await expect(planDialog).toBeVisible();

    await planDialog.getByTestId('add-plan-name').fill('default-plan');
    await planDialog.getByTestId('add-plan-repo-select').click();
    await page.getByRole('option', { name: 'default-repo', exact: true }).click();
    await expect(planDialog.getByTestId('add-plan-repo-select')).toContainText('default-repo');

    await planDialog.getByTestId('add-plan-path-add').click();
    const pathInput = planDialog.getByTestId('add-plan-path-input').last();
    await pathInput.fill(dataPath);
    await planDialog.getByTestId('add-plan-name').click();
    await expect(pathInput).toHaveValue(dataPath);

    await planDialog.getByTestId('add-plan-submit').click();
    await expect(page.getByRole('dialog')).toHaveCount(0);

    const planSidebarItem = page.getByTestId('sidebar-item-plan-default-plan');
    await expect(planSidebarItem).toBeVisible();

    // 4. Trigger first backup and wait for backup + indexed snapshot completion.
    await planSidebarItem.click();
    await expect(page).toHaveURL(/#\/plan\/default-plan$/);

    await page.getByTestId('plan-backup-now').click();
    await page.getByRole('tab', { name: 'List View' }).click();

    await expect(
      page
        .locator('[data-testid="operation-row"][data-op-type="Backup"][data-status="success"]')
        .first(),
    ).toBeVisible({ timeout: 60_000 });
    await expect(
      page
        .locator('[data-testid="operation-row"][data-op-type="Snapshot"][data-status="success"]')
        .first(),
    ).toBeVisible({ timeout: 60_000 });

    // 5. Restart the backrest server process against the same dataDir/config.json.
    await backrest.restart();

    // 6. Verify clean UI recovery and persisted backup history after restart.
    await page.goto(backrest.url);
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(page.getByTestId('sidebar-item-repo-default-repo')).toBeVisible();
    await expect(page.getByTestId('sidebar-item-plan-default-plan')).toBeVisible();

    await page.getByTestId('sidebar-item-plan-default-plan').click();
    await page.getByRole('tab', { name: 'List View' }).click();
    await expect(
      page
        .locator('[data-testid="operation-row"][data-op-type="Backup"][data-status="success"]')
        .first(),
    ).toBeVisible({ timeout: 30_000 });
    await expect(
      page
        .locator('[data-testid="operation-row"][data-op-type="Snapshot"][data-status="success"]')
        .first(),
    ).toBeVisible({ timeout: 30_000 });

    // 7. Apply a live config change after restart to ensure applyConfig succeeds cleanly.
    await page.getByTestId('sidebar-add-plan').click();
    const secondPlanDialog = page.getByRole('dialog');
    await expect(secondPlanDialog).toBeVisible();

    await secondPlanDialog.getByTestId('add-plan-name').fill('second-plan');
    await secondPlanDialog.getByTestId('add-plan-repo-select').click();
    await page.getByRole('option', { name: 'default-repo', exact: true }).click();
    await secondPlanDialog.getByTestId('add-plan-path-add').click();
    await secondPlanDialog.getByTestId('add-plan-path-input').last().fill(dataPath);
    await secondPlanDialog.getByTestId('add-plan-name').click();
    await secondPlanDialog.getByTestId('add-plan-submit').click();

    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(page.getByTestId('sidebar-item-plan-second-plan')).toBeVisible();

    await page.getByTestId('sidebar-item-plan-second-plan').click();
    await page.getByRole('tab', { name: 'List View' }).click();
    await expect(
      page
        .locator('[data-testid="operation-row"][data-op-type="Backup"][data-status="pending"]')
        .first(),
    ).toBeVisible({ timeout: 30_000 });

    const logs = backrest.logs();
    expect(logs).not.toContain('failed to apply config');
    expect(logs).not.toContain('FATAL');
  });
});
