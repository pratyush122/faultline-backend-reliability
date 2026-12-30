import { expect, test } from '@playwright/test';

test.describe('Faultline Dashboard (static CI snapshot mode)', () => {
  test('renders overview, filters runs, inspects swimlane timeline, and stays honest across pages', async ({
    page,
  }) => {
    const consoleErrors: string[] = [];
    const pageErrors: string[] = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto('/');

    // Overview KPIs derived from real CI demo-snapshot.json (20 runs: 11 PASS, 9 FAIL).
    await expect(page.getByRole('heading', { name: 'Reliability overview' })).toBeVisible();
    await expect(page.getByText('Static CI Snapshot').first()).toBeVisible();
    await expect(page.getByText('11 passed · 9 failed')).toBeVisible();
    await expect(page.locator('.recharts-wrapper').first()).toBeVisible();
    await page.screenshot({ path: 'test-results/overview-desktop.png', fullPage: true });

    // Navigate to Test Runs and verify filtering.
    await page.getByRole('button', { name: 'Test Runs' }).click();
    await expect(page.getByRole('heading', { name: 'Test runs' })).toBeVisible();
    await expect(page.getByText('20 / 20')).toBeVisible();

    await page.getByLabel('Filter by verdict').selectOption('FAIL');
    await expect(page.getByText('9 / 20')).toBeVisible();

    await page.getByLabel('Search test runs').fill('deploy-sigterm-buggy');
    await expect(page.getByText('1 / 20')).toBeVisible();

    // Open deploy-sigterm-buggy Run Details and inspect timeline swimlane.
    await page.getByRole('button', { name: 'deploy-sigterm-buggy' }).click();
    await expect(page.getByRole('heading', { name: 'deploy-sigterm-buggy' })).toBeVisible();
    await expect(page.getByText('Deploy & shutdown telemetry')).toBeVisible();
    await expect(page.getByText('SIGTERM', { exact: true })).toBeVisible();

    const swimlane = page.getByRole('group', { name: 'Monotonic execution timeline swimlanes' });
    await expect(swimlane).toBeVisible();
    await swimlane.getByRole('button', { name: /shutdown_started/ }).click();
    await expect(page.getByTestId('event-inspector')).toBeVisible();
    await expect(page.getByTestId('event-inspector')).toContainText('shutdown_started');
    await page.screenshot({ path: 'test-results/run-details-desktop.png', fullPage: true });

    // Switch through all investigation tabs.
    await page.getByRole('tab', { name: /^Invariants/ }).click();
    await expect(page.getByText('Expected:').first()).toBeVisible();

    await page.getByRole('tab', { name: /^Requests/ }).click();
    await expect(page.getByRole('columnheader', { name: 'Outcome' })).toBeVisible();

    await page.getByRole('tab', { name: /^Containers/ }).click();
    await expect(page.getByRole('columnheader', { name: 'Exit Code' })).toBeVisible();

    await page.getByRole('tab', { name: 'Replay & JSON' }).click();
    await expect(page.getByText(/faultline replay artifacts\//)).toBeVisible();

    // Verify crash-after-payment FAIL run also renders timeline and copy button.
    await page.getByRole('button', { name: 'Back to test runs' }).click();
    await page.getByLabel('Search test runs').fill('crash-after-payment');
    await page.getByLabel('Filter by verdict').selectOption('FAIL');
    await expect(page.getByText('1 / 20')).toBeVisible();
    await page.getByRole('button', { name: 'crash-after-payment' }).click();
    await expect(page.getByRole('heading', { name: 'crash-after-payment' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Copy replay cmd' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Copy link' })).toBeVisible();

    // Zoom controls update zoom readout.
    await page.getByRole('button', { name: 'Zoom in timeline' }).click();
    await expect(page.getByText('2x', { exact: true })).toBeVisible();

    // Navigate to Compare page via sidebar and verify invariants, swap, and both swimlanes.
    await page.getByRole('button', { name: 'Compare' }).click();
    await expect(page.getByRole('heading', { name: 'Trace & invariant diff' })).toBeVisible();
    await expect(page.getByText('REGRESSED', { exact: true }).first()).toBeVisible();
    await expect(page.getByTestId('compare-baseline-panel')).toBeVisible();
    await expect(page.getByTestId('compare-target-panel')).toBeVisible();
    await expect(
      page.getByRole('group', { name: 'Monotonic execution timeline swimlanes' }),
    ).toHaveCount(2);
    await expect(page).toHaveURL(/\?compare=[^,&]+,[^,&]+/);
    await page.getByRole('button', { name: 'Swap baseline and target runs' }).click();
    await expect(page.getByText('FIXED', { exact: true }).first()).toBeVisible();
    await page.screenshot({ path: 'test-results/compare-desktop.png', fullPage: true });

    // Invariants page shows real demo schema candidates awaiting human approval.
    await page.getByRole('button', { name: 'Invariants' }).click();
    await expect(page.getByRole('heading', { name: 'Schema Invariant Review' })).toBeVisible();
    await expect(page.getByText('inventory_stock_non_negative')).toBeVisible();
    await expect(page.getByText('pending review').first()).toBeVisible();

    // Projects page shows derived real run count.
    await page.getByRole('button', { name: 'Projects' }).click();
    await expect(page.getByRole('heading', { name: 'Projects' })).toBeVisible();
    await expect(page.getByText('20', { exact: true })).toBeVisible();

    // Workers page must stay honest (zero fabricated workers in snapshot mode).
    await page.getByRole('button', { name: 'Workers' }).click();
    await expect(
      page.getByText('Live worker telemetry unavailable in Static CI Snapshot mode'),
    ).toBeVisible();

    // Settings page exposes Live Control-Plane API controls.
    await page.getByRole('button', { name: 'Settings' }).click();
    await page.getByRole('button', { name: /Live Control-Plane API/ }).click();
    await expect(page.getByLabel('API base URL')).toBeVisible();
    await expect(page.getByLabel('API Bearer token')).toBeVisible();

    expect(consoleErrors, `console errors: ${consoleErrors.join('; ')}`).toEqual([]);
    expect(pageErrors, `page errors: ${pageErrors.join('; ')}`).toEqual([]);
  });

  test('opens Compare via Overview CTA and resolves ?compare and ?run permalinks safely', async ({
    page,
  }) => {
    const consoleErrors: string[] = [];
    const pageErrors: string[] = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.setViewportSize({ width: 1280, height: 800 });

    // Overview CTA opens ComparePage with showcase PASS vs FAIL pair.
    await page.goto('/');
    await expect(page.getByRole('button', { name: 'Compare PASS vs FAIL' })).toBeVisible();
    await page.getByRole('button', { name: 'Compare PASS vs FAIL' }).click();
    await expect(page.getByRole('heading', { name: 'Trace & invariant diff' })).toBeVisible();
    await expect(page.getByText('REGRESSED', { exact: true }).first()).toBeVisible();
    await expect(page.getByTestId('compare-baseline-panel')).toBeVisible();
    await expect(page.getByTestId('compare-target-panel')).toBeVisible();

    // Preset pill switches cleanly to duplicate-checkout.
    await page.getByRole('button', { name: 'duplicate-checkout: PASS vs FAIL' }).click();
    await expect(page).toHaveURL(/\?compare=run-f7319abace4fd707,run-4eef635621c98492/);
    await expect(page.getByTestId('compare-baseline-panel')).toContainText('duplicate-checkout');
    await expect(page.getByTestId('compare-target-panel')).toContainText('duplicate-checkout');

    // Direct ?compare permalink loads ComparePage cleanly.
    await page.goto('/?compare=run-c1a7427cdc2e18ef,run-53de0d8710cfef48');
    await expect(page.getByRole('heading', { name: 'Trace & invariant diff' })).toBeVisible();
    await expect(page.getByText('REGRESSED', { exact: true }).first()).toBeVisible();
    await expect(
      page.getByRole('group', { name: 'Monotonic execution timeline swimlanes' }),
    ).toHaveCount(2);

    // Direct ?run permalink loads RunDetailsPage directly.
    await page.goto('/?run=run-dd73e99588255b8d');
    await expect(page.getByRole('heading', { name: 'deploy-sigterm-buggy' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Copy link' })).toBeVisible();

    // Invalid/unknown URL params never render arbitrary URL text and fall back cleanly.
    await page.goto('/?run=unknown-bogus-id-999');
    await expect(page.getByRole('heading', { name: 'Reliability overview' })).toBeVisible();
    await expect(page.getByText('unknown-bogus-id-999')).toHaveCount(0);

    expect(consoleErrors, `console errors: ${consoleErrors.join('; ')}`).toEqual([]);
    expect(pageErrors, `page errors: ${pageErrors.join('; ')}`).toEqual([]);
  });

  test('opens mobile navigation drawer cleanly on 390x844 viewport', async ({ page }) => {
    const consoleErrors: string[] = [];
    const pageErrors: string[] = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto('/');

    await expect(page.getByRole('heading', { name: 'Reliability overview' })).toBeVisible();
    await page.getByRole('button', { name: 'Open navigation' }).click();
    await page.getByRole('button', { name: 'Test Runs' }).click();
    await expect(page.getByRole('heading', { name: 'Test runs' })).toBeVisible();
    await page.screenshot({ path: 'test-results/runs-mobile.png', fullPage: true });

    expect(consoleErrors, `console errors: ${consoleErrors.join('; ')}`).toEqual([]);
    expect(pageErrors, `page errors: ${pageErrors.join('; ')}`).toEqual([]);
  });
});
