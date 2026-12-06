import type { Locator, Page } from '@playwright/test';
import { test, expect } from '../harness/fixtures';
import type { BackrestInstance } from '../harness/backrest';
import { seedInstance, seedPlan, seedRepo } from '../harness/seed';

const LONG_REPO_ID =
  'very_long_repository_identifier_with_underscores-and-hyphens-0123456789abcdef';
const LONG_PLAN_ID =
  'very_long_plan_identifier_with_underscores-and-hyphens-0123456789abcdef_extra';

async function seedLongNamedResources(backrest: BackrestInstance) {
  await seedInstance(backrest);
  await seedRepo(backrest, LONG_REPO_ID);
  const dataPath = await backrest.makeTestData({ 'sample.txt': 'seeded content' });
  await seedPlan(backrest, LONG_PLAN_ID, LONG_REPO_ID, [dataPath]);
}

function trackFatalErrors(page: Page) {
  const pageErrors: string[] = [];
  const consoleErrors: string[] = [];

  page.on('pageerror', (err) => {
    pageErrors.push(err.message);
  });
  page.on('console', (msg) => {
    if (msg.type() !== 'error') return;
    const text = msg.text();
    // WebKit/Chromium can log a benign resource cancellation message when an
    // active ConnectRPC fetch stream aborts during page reload.
    if (/Failed to load resource: cancelled|ERR_ABORTED/i.test(text)) return;
    consoleErrors.push(text);
  });

  return () => {
    expect(pageErrors, 'unexpected uncaught page errors').toEqual([]);
    expect(consoleErrors, 'unexpected console errors').toEqual([]);
  };
}

async function expectElementWithinHorizontalBounds(
  locator: Locator,
  minX: number,
  maxX: number,
) {
  await expect(async () => {
    const box = await locator.boundingBox();
    expect(box).not.toBeNull();
    expect(box!.width).toBeGreaterThan(0);
    expect(box!.height).toBeGreaterThan(0);
    expect(box!.x).toBeGreaterThanOrEqual(minX - 1);
    expect(box!.x + box!.width).toBeLessThanOrEqual(maxX + 1);
  }).toPass();
}

async function expectAccessibleSidebarEditButton(
  page: Page,
  sidebarContainer: Locator,
  rowTestId: string,
  editLabel: string,
  opts: { hover?: boolean } = {},
) {
  const row = sidebarContainer.getByTestId(rowTestId);
  await expect(row).toBeVisible();
  if (opts.hover) {
    await row.hover();
  }

  const editButton = row.getByRole('button', { name: editLabel });
  await expect(editButton).toBeVisible();
  await expect(editButton).toBeEnabled();
  await expect(editButton).toHaveAttribute('aria-label', editLabel);

  const rowOverflow = await row.evaluate((el) => el.scrollWidth > el.clientWidth + 1);
  expect(rowOverflow).toBe(false);
  const containerOverflow = await sidebarContainer.evaluate(
    (el) => el.scrollWidth > el.clientWidth + 1,
  );
  expect(containerOverflow).toBe(false);

  // Retry across CSS drawer/dialog transitions until the container and edit
  // button settle at their final horizontal positions.
  await expect(async () => {
    const containerBox = await sidebarContainer.boundingBox();
    expect(containerBox).not.toBeNull();
    expect(containerBox!.x).toBeGreaterThanOrEqual(-1);

    const viewportWidth = page.viewportSize()?.width ?? containerBox!.x + containerBox!.width;
    const minX = Math.max(0, containerBox!.x);
    const maxX = Math.min(viewportWidth, containerBox!.x + containerBox!.width);

    const editBox = await editButton.boundingBox();
    expect(editBox).not.toBeNull();
    expect(editBox!.width).toBeGreaterThan(0);
    expect(editBox!.height).toBeGreaterThan(0);
    expect(editBox!.x).toBeGreaterThanOrEqual(minX - 1);
    expect(editBox!.x + editBox!.width).toBeLessThanOrEqual(maxX + 1);
  }).toPass();

  return { row, editButton };
}

async function expectDialogAndCloseViaCloseButton(
  page: Page,
  expectedTitle: string,
  inputTestId: string,
  expectedValue: string,
) {
  const dialog = page.getByRole('dialog').filter({ hasText: expectedTitle });
  await expect(dialog).toBeVisible();
  await expect(page.getByRole('dialog')).toHaveCount(1);

  const nameInput = dialog.getByTestId(inputTestId);
  await expect(nameInput).toHaveValue(expectedValue);
  await expect(nameInput).toBeDisabled();

  const closeButton = dialog.getByRole('button', { name: 'Close', exact: true });
  await expect(closeButton).toBeVisible();
  await expect(closeButton).toHaveAttribute('aria-label', 'Close');
  const viewportWidth = page.viewportSize()?.width;
  if (viewportWidth !== undefined) {
    await expectElementWithinHorizontalBounds(closeButton, 0, viewportWidth);
  }

  await closeButton.click();
  await expect(page.getByRole('dialog')).toHaveCount(0);
}

async function expectPlanViewVisibleWithoutClipping(page: Page) {
  await expect(page).toHaveURL(new RegExp(`#/plan/${LONG_PLAN_ID}$`));
  const heading = page.getByRole('heading', { name: LONG_PLAN_ID });
  const editPlanButton = page.getByTestId('plan-edit');
  const backupNowButton = page.getByTestId('plan-backup-now');

  await expect(heading).toBeVisible();
  await expect(editPlanButton).toBeVisible();
  await expect(editPlanButton).toBeEnabled();
  await expect(backupNowButton).toBeVisible();

  const viewportWidth = page.viewportSize()?.width;
  if (viewportWidth !== undefined) {
    await expectElementWithinHorizontalBounds(heading, 0, viewportWidth);
    await expectElementWithinHorizontalBounds(editPlanButton, 0, viewportWidth);
    await expectElementWithinHorizontalBounds(backupNowButton, 0, viewportWidth);
  }
}

test.describe('seeded ui navigation', () => {
  test('desktop sidebar keeps long-named plan/repo edit buttons unclipped and closes edit modals via Close', async ({
    page,
    backrest,
  }) => {
    await seedLongNamedResources(backrest);
    const assertNoFatalErrors = trackFatalErrors(page);

    await page.goto(backrest.url);

    const sidebar = page.getByTestId('sidebar');
    await expect(sidebar).toBeVisible();
    await expect(page.getByRole('dialog')).toHaveCount(0);

    const sidebarContent = sidebar.getByTestId('sidebar-content');
    const { row: planRow, editButton: planEditButton } = await expectAccessibleSidebarEditButton(
      page,
      sidebarContent,
      `sidebar-item-plan-${LONG_PLAN_ID}`,
      'Edit Plan',
      { hover: true },
    );
    const { row: repoRow, editButton: repoEditButton } = await expectAccessibleSidebarEditButton(
      page,
      sidebarContent,
      `sidebar-item-repo-${LONG_REPO_ID}`,
      'Edit Repo',
      { hover: true },
    );

    await planRow.hover();
    await planEditButton.click();
    expect(page.url()).not.toContain('#/plan/');
    await expectDialogAndCloseViaCloseButton(page, 'Update Plan', 'add-plan-name', LONG_PLAN_ID);

    await repoRow.hover();
    await repoEditButton.click();
    expect(page.url()).not.toContain('#/repo/');
    await expectDialogAndCloseViaCloseButton(
      page,
      'Edit Restic Repository',
      'add-repo-name',
      LONG_REPO_ID,
    );

    await planRow.getByRole('button', { name: LONG_PLAN_ID }).click();
    await expectPlanViewVisibleWithoutClipping(page);

    await page.getByTestId('plan-edit').click();
    await expectDialogAndCloseViaCloseButton(page, 'Update Plan', 'add-plan-name', LONG_PLAN_ID);

    assertNoFatalErrors();
  });

  test('mobile drawer and PlanView keep long-named plan/repo edit controls accessible', async ({
    page,
    backrest,
  }) => {
    await page.setViewportSize({ width: 375, height: 812 });
    await seedLongNamedResources(backrest);
    const assertNoFatalErrors = trackFatalErrors(page);

    await page.goto(backrest.url);
    await expect(page.getByTestId('sidebar')).toBeHidden();
    await expect(page.getByRole('dialog')).toHaveCount(0);

    await page.getByRole('button', { name: 'Menu', exact: true }).click();
    const drawer = page.getByRole('dialog');
    await expect(drawer).toBeVisible();
    const drawerContent = drawer.getByTestId('sidebar-content');
    await expect(drawerContent).toBeVisible();

    const { editButton: mobilePlanEdit } = await expectAccessibleSidebarEditButton(
      page,
      drawerContent,
      `sidebar-item-plan-${LONG_PLAN_ID}`,
      'Edit Plan',
    );
    await expectAccessibleSidebarEditButton(
      page,
      drawerContent,
      `sidebar-item-repo-${LONG_REPO_ID}`,
      'Edit Repo',
    );

    await mobilePlanEdit.click();
    await expectDialogAndCloseViaCloseButton(page, 'Update Plan', 'add-plan-name', LONG_PLAN_ID);

    await page.getByRole('button', { name: 'Menu', exact: true }).click();
    const navDrawer = page.getByRole('dialog');
    await navDrawer
      .getByTestId(`sidebar-item-plan-${LONG_PLAN_ID}`)
      .getByRole('button', { name: LONG_PLAN_ID })
      .click();
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expectPlanViewVisibleWithoutClipping(page);

    await page.getByTestId('plan-edit').click();
    await expectDialogAndCloseViaCloseButton(page, 'Update Plan', 'add-plan-name', LONG_PLAN_ID);

    assertNoFatalErrors();
  });

  test('page reloads recover cleanly on seeded plan and repo views without hangs or fatal errors', async ({
    page,
    backrest,
  }) => {
    await seedLongNamedResources(backrest);
    const assertNoFatalErrors = trackFatalErrors(page);

    await page.goto(`${backrest.url}/#/plan/${LONG_PLAN_ID}`);

    const sidebar = page.getByTestId('sidebar');
    await expectPlanViewVisibleWithoutClipping(page);
    await expect(sidebar.getByTestId(`sidebar-item-plan-${LONG_PLAN_ID}`)).toBeVisible();
    await expect(sidebar.getByTestId(`sidebar-item-repo-${LONG_REPO_ID}`)).toBeVisible();
    await expect(page.getByRole('dialog')).toHaveCount(0);

    for (let i = 0; i < 2; i++) {
      await page.reload();
      await expectPlanViewVisibleWithoutClipping(page);
      await expect(sidebar.getByTestId(`sidebar-item-plan-${LONG_PLAN_ID}`)).toBeVisible();
      await expect(sidebar.getByTestId(`sidebar-item-repo-${LONG_REPO_ID}`)).toBeVisible();
      await expect(page.getByRole('dialog')).toHaveCount(0);
    }

    await sidebar
      .getByTestId(`sidebar-item-repo-${LONG_REPO_ID}`)
      .getByRole('button', { name: LONG_REPO_ID })
      .click();
    await expect(page).toHaveURL(new RegExp(`#/repo/${LONG_REPO_ID}$`));
    await expect(page.getByRole('heading', { name: LONG_REPO_ID })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Index Snapshots' })).toBeVisible();

    for (let i = 0; i < 2; i++) {
      await page.reload();
      await expect(page).toHaveURL(new RegExp(`#/repo/${LONG_REPO_ID}$`));
      await expect(page.getByRole('heading', { name: LONG_REPO_ID })).toBeVisible();
      await expect(page.getByRole('button', { name: 'Index Snapshots' })).toBeVisible();
      await expect(sidebar.getByTestId(`sidebar-item-repo-${LONG_REPO_ID}`)).toBeVisible();
      await expect(page.getByRole('dialog')).toHaveCount(0);
    }

    assertNoFatalErrors();
  });
});
