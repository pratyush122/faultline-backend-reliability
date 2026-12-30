import { createRequire } from 'node:module';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const REPO_ROOT = path.resolve(__dirname, '..');

const require = createRequire(import.meta.url);
const { chromium } = require(path.join(REPO_ROOT, 'web', 'node_modules', '@playwright', 'test'));

const LIVE_URL =
  process.env.FAULTLINE_DEMO_URL || 'https://pratyush122.github.io/faultline-backend-reliability/';
const OUT_DIR = process.env.DEMO_FRAME_DIR || path.join(os.tmpdir(), 'faultline-demo-frames');
fs.rmSync(OUT_DIR, { recursive: true, force: true });
fs.mkdirSync(OUT_DIR, { recursive: true });

function findLocalChromium() {
  if (process.env.CHROME_PATH && fs.existsSync(process.env.CHROME_PATH)) {
    return process.env.CHROME_PATH;
  }
  const base = process.env.LOCALAPPDATA ? path.join(process.env.LOCALAPPDATA, 'ms-playwright') : '';
  if (base && fs.existsSync(base)) {
    const dirs = fs.readdirSync(base).filter((d) => d.startsWith('chromium-')).sort().reverse();
    for (const d of dirs) {
      const candidate = path.join(base, d, 'chrome-win64', 'chrome.exe');
      if (fs.existsSync(candidate)) return candidate;
    }
  }
  return undefined;
}

async function pause(ms) {
  await new Promise((r) => setTimeout(r, ms));
}

async function run() {
  const executablePath = findLocalChromium();
  const browser = await chromium.launch({
    headless: true,
    ...(executablePath ? { executablePath } : {}),
  });
  const context = await browser.newContext({
    viewport: { width: 1280, height: 720 },
    deviceScaleFactor: 1,
  });
  const page = await context.newPage();
  page.setDefaultTimeout(20000);

  const frames = [];
  let idx = 0;

  const setCaption = async (text) => {
    await page.evaluate((label) => {
      let el = document.getElementById('fl-demo-caption');
      if (!el) {
        el = document.createElement('div');
        el.id = 'fl-demo-caption';
        Object.assign(el.style, {
          position: 'fixed',
          top: '12px',
          left: '50%',
          transform: 'translateX(-50%)',
          zIndex: '9999',
          padding: '5px 14px',
          borderRadius: '999px',
          background: 'rgba(15, 23, 42, 0.94)',
          border: '1px solid rgba(59, 130, 246, 0.6)',
          color: '#F1F5F9',
          fontFamily: 'system-ui, -apple-system, Segoe UI, sans-serif',
          fontSize: '12px',
          fontWeight: '600',
          letterSpacing: '0.01em',
          boxShadow: '0 8px 24px rgba(0, 0, 0, 0.45)',
          pointerEvents: 'none',
          whiteSpace: 'nowrap',
        });
        document.body.appendChild(el);
      }
      el.textContent = label;
    }, text);
  };

  const snap = async (slug, durationSec, caption) => {
    if (caption) await setCaption(caption);
    await pause(300);
    idx += 1;
    const filename = `${String(idx).padStart(2, '0')}-${slug}.png`;
    const full = path.join(OUT_DIR, filename);
    await page.screenshot({ path: full });
    frames.push({ file: full, duration: durationSec });
    console.log(`Captured ${filename} (${durationSec}s)`);
  };

  console.log(`Capturing live dashboard: ${LIVE_URL}`);
  await page.goto(LIVE_URL, { waitUntil: 'networkidle' });
  await page.getByRole('heading', { name: 'Reliability overview' }).waitFor();
  await pause(600);

  // Scene 1: Overview
  await snap('overview-top', 6, '1/6 · Overview — 20 real CI-captured runs (11 PASS · 9 FAIL)');
  await page.evaluate(() => window.scrollTo(0, 420));
  await snap('overview-charts', 5, '1/6 · Scenario outcomes & top violated business invariants');
  await page.evaluate(() => window.scrollTo(0, 0));

  // Scene 2: Test Runs filter + crash-after-payment FAIL
  await page.getByRole('button', { name: 'Test Runs' }).click();
  await page.getByRole('heading', { name: 'Test runs' }).waitFor();
  await page.getByLabel('Filter by verdict').selectOption('FAIL');
  await page.getByLabel('Search test runs').fill('crash-after-payment');
  await snap('runs-filter-crash-fail', 4, '2/6 · Filter Test Runs → crash-after-payment (FAIL)');

  await page.getByRole('button', { name: 'crash-after-payment' }).first().click();
  await page.getByRole('heading', { name: 'crash-after-payment' }).waitFor();
  await snap('crash-fail-top', 6, '2/6 · buggy-payment crashed & retried → duplicate charge FAIL');

  await page.evaluate(() => window.scrollTo(0, 320));
  const crashSwim = page.getByRole('group', { name: 'Monotonic execution timeline swimlanes' });
  const faultBtn = crashSwim.getByRole('button', { name: /fault_triggered/ }).first();
  if (await faultBtn.count()) {
    await faultBtn.click();
  }
  await snap('crash-fail-timeline', 6, '2/6 · Swimlane timeline — fault_triggered payload inspector');
  await page.evaluate(() => window.scrollTo(0, 0));

  // Scene 3: crash-after-payment PASS (correct)
  await page.getByRole('button', { name: 'Back to test runs' }).click();
  await page.getByLabel('Filter by verdict').selectOption('PASS');
  await page.getByLabel('Search test runs').fill('crash-after-payment');
  await page.getByRole('button', { name: 'crash-after-payment' }).first().click();
  await page.getByRole('heading', { name: 'crash-after-payment' }).waitFor();
  await snap('crash-pass-top', 6, '3/6 · Same crash scenario on correct state machine (PASS)');
  await page.getByRole('tab', { name: /^Invariants/ }).click();
  await snap('crash-pass-invariants', 6, '3/6 · All 3 persistent-data invariants PASS after recovery');

  // Scene 4: deploy-sigterm-buggy + #6 shutdown_started
  await page.getByRole('button', { name: 'Back to test runs' }).click();
  await page.getByLabel('Filter by verdict').selectOption('ALL');
  await page.getByLabel('Search test runs').fill('deploy-sigterm-buggy');
  await page.getByRole('button', { name: 'deploy-sigterm-buggy' }).first().click();
  await page.getByRole('heading', { name: 'deploy-sigterm-buggy' }).waitFor();
  await snap('deploy-buggy-top', 6, '4/6 · Deploy SIGTERM test — 2/2 in-flight requests lost');

  const deploySwim = page.getByRole('group', { name: 'Monotonic execution timeline swimlanes' });
  await deploySwim.getByRole('button', { name: /shutdown_started/ }).click();
  await page.getByTestId('event-inspector').waitFor();
  await page.evaluate(() => window.scrollTo(0, 480));
  await snap('deploy-buggy-inspector', 7, '4/6 · #6 shutdown_started marker & redacted JSON event');
  await page.evaluate(() => window.scrollTo(0, 0));

  // Scene 5: Schema Invariant Review
  await page.getByRole('button', { name: 'Invariants' }).click();
  await page.getByRole('heading', { name: 'Schema Invariant Review' }).waitFor();
  await snap('invariants-review', 6, '5/6 · Schema invariant suggestions (pending human approval)');
  await page.evaluate(() => window.scrollTo(0, 380));
  await snap('invariants-sql', 5, '5/6 · Read-only SQL checks derived from checkout schema');
  await page.evaluate(() => window.scrollTo(0, 0));

  // Scene 6: Workers honesty check
  await page.getByRole('button', { name: 'Workers' }).click();
  await page.getByText('Live worker telemetry unavailable in Static CI Snapshot mode').waitFor();
  await snap('workers-honest', 6, '6/6 · Honest static mode — zero fabricated live workers');

  await browser.close();

  const manifest = path.join(OUT_DIR, 'frames.json');
  fs.writeFileSync(manifest, JSON.stringify(frames, null, 2));
  console.log(`Saved ${frames.length} frames to ${manifest}`);
}

run().catch((err) => {
  console.error(err);
  process.exit(1);
});
