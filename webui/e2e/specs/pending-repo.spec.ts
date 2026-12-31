import { test, expect } from '../harness/fixtures';
import { seedInstance, seedRepo } from '../harness/seed';

const GOOD_PASSWORD = 'test-password-12345';
const WRONG_PASSWORD = 'totally-wrong-password';

/**
 * End-to-end coverage for the two-step "Save Anyway (Pending)" repository
 * creation flow and live recovery to an active repository:
 *
 * 1. Attempting to add a repo with wrong credentials fails synchronously,
 *    keeping AddRepoModal open and switching the footer Submit button to
 *    "Save Anyway (Pending)" (without an inline error banner in the modal body).
 * 2. Clicking Submit again persists the repo as pending (guid=""),
 *    closes the modal, and navigates directly to the pending RepoView.
 * 3. The pending RepoView hides normal repo actions & Stats tab, renders the
 *    pending banner, and displays the isolated live retrying OperationInitialize
 *    with the error and retry backoff status.
 * 4. Editing the pending repo (updating path & password — with password enabled
 *    and no URI-change warning) initializes the repo and transitions RepoView
 *    live to active mode.
 * 5. A plan targeting the newly initialized repo completes a real backup.
 */
test.describe('pending repository lifecycle', () => {
  test('save failed repo as pending, observe retrying init op, fix via Edit Repo, and run a backup', async ({
    page,
    backrest,
  }) => {
    await seedInstance(backrest);
    await seedRepo(backrest, 'existing-repo', GOOD_PASSWORD);
    const dataPath = await backrest.makeTestData({
      'hello.txt': 'pending repo recovery test',
    });

    await page.goto(backrest.url);
    await expect(page.getByTestId('sidebar-item-repo-existing-repo')).toBeVisible();

    // 1. Attempt to add a repo pointing at existing-repo with the wrong password.
    await page.getByTestId('sidebar-add-repo').click();
    const dialog = page.getByRole('dialog');
    await expect(dialog).toBeVisible();

    await dialog.getByTestId('add-repo-name').fill('pending-repo');
    await dialog.getByTestId('add-repo-uri').fill(backrest.repoPath('existing-repo'));
    // Dismiss the URI autocomplete popover by refocusing the name field.
    await dialog.getByTestId('add-repo-name').click();
    await dialog.getByTestId('add-repo-password').fill(WRONG_PASSWORD);

    const submitButton = dialog.getByTestId('add-repo-submit');
    await submitButton.click();

    // Footer Submit button transitions to "Save Anyway (Pending)" without an
    // inline error banner in the modal body; repo is not added yet.
    await expect(submitButton).toContainText(/save anyway/i, {
      timeout: 15_000,
    });
    await expect(dialog.getByTestId('add-repo-init-error')).toHaveCount(0);
    await expect(page.getByTestId('sidebar-item-repo-pending-repo')).toHaveCount(0);

    // 2. Click Submit again to save as pending -> closes modal and navigates to pending RepoView.
    await submitButton.click();
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(page).toHaveURL(/#\/repo\/pending-repo$/);

    const pendingSidebarRow = page.getByTestId('sidebar-item-repo-pending-repo');
    await expect(pendingSidebarRow).toBeVisible();
    await expect(
      pendingSidebarRow.getByTestId('resource-status-pending'),
    ).toBeVisible();

    // 3. Pending RepoView renders banner, hides normal tasks/Stats, and shows
    //    the live retrying OperationInitialize with error details.
    await expect(page.getByTestId('repo-pending-banner')).toBeVisible();
    await expect(
      page.getByRole('button', { name: 'Index Snapshots' }),
    ).toHaveCount(0);
    await expect(page.getByTestId('view-tab-stats')).toHaveCount(0);

    await page.getByTestId('view-tab-list').click();
    const initRow = page
      .locator('[data-testid="operation-row"][data-op-type="Initialize"]')
      .first();
    await expect(initRow).toBeVisible({ timeout: 30_000 });
    await expect(initRow).toContainText(/waiting for retry/i, {
      timeout: 30_000,
    });

    // 4. Edit Repo -> password is editable, changing URI shows no edit warning,
    //    and submitting valid URI + password initializes live to active RepoView.
    await page.getByTestId('repo-edit').click();
    const editDialog = page.getByRole('dialog');
    await expect(editDialog).toBeVisible();

    const editPasswordInput = editDialog.getByTestId('add-repo-password');
    await expect(editPasswordInput).toBeEnabled();

    await editDialog.getByTestId('add-repo-uri').fill(backrest.repoPath('pending-repo'));
    // Dismiss the URI autocomplete popover by focusing the enabled password field
    // (add-repo-name is disabled in edit mode).
    await editPasswordInput.click();
    await expect(
      editDialog.getByTestId('add-repo-uri-change-warning'),
    ).toHaveCount(0);
    await editPasswordInput.fill(GOOD_PASSWORD);

    await editDialog.getByTestId('add-repo-submit').click();
    await expect(page.getByRole('dialog')).toHaveCount(0, { timeout: 30_000 });

    // Live transition to active RepoView without reload.
    await expect(page.getByTestId('repo-pending-banner')).toHaveCount(0, {
      timeout: 15_000,
    });
    await expect(
      page.getByRole('button', { name: 'Index Snapshots' }),
    ).toBeVisible();
    await expect(page.getByTestId('view-tab-stats')).toBeVisible();
    await expect(
      pendingSidebarRow.getByTestId('resource-status-pending'),
    ).toHaveCount(0);

    // 5. Create a plan targeting the initialized repo and verify backup succeeds.
    await page.getByTestId('sidebar-add-plan').click();
    const planDialog = page.getByRole('dialog');
    await expect(planDialog).toBeVisible();

    await planDialog.getByTestId('add-plan-name').fill('pending-plan');
    await planDialog.getByTestId('add-plan-repo-select').click();
    await page.getByRole('option', { name: 'pending-repo', exact: true }).click();

    await planDialog.getByTestId('add-plan-path-add').click();
    const pathInput = planDialog.getByTestId('add-plan-path-input').last();
    await pathInput.fill(dataPath);
    await planDialog.getByTestId('add-plan-name').click();

    await planDialog.getByTestId('add-plan-submit').click();
    await expect(page.getByRole('dialog')).toHaveCount(0);

    await page.getByTestId('sidebar-item-plan-pending-plan').click();
    await expect(page).toHaveURL(/#\/plan\/pending-plan$/);

    await page.getByTestId('plan-backup-now').click();
    await page.getByTestId('view-tab-list').click();

    const successfulBackup = page.locator(
      '[data-testid="operation-row"][data-op-type="Backup"][data-status="success"]',
    );
    await expect(successfulBackup).toBeVisible({ timeout: 60_000 });
  });
});
