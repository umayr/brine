const { test, expect } = require('@playwright/test');
const parts = require('./host-parts');
const { apiStackPath, stackPath, webStackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_FIXTURE_BASE_URL;
const stack = 'observability';

const review = action => parts.review(stack, { button: 'Apply', fields: action === 'teardown' ? '<input type="text" name="confirm" aria-label="Confirm">' : '' });

// A lifecycle action of a stack on this machine is planned and reviewed first;
// nothing is sent to the engine by the button itself, and the stack page never
// calls a lifecycle endpoint of its own.
for (const action of ['start', 'stop', 'restart', 'down', 'teardown']) {
  test(`${action} opens a review and sends nothing until it is applied`, async ({ page }) => {
    const planned = [], lifecycle = [];
    await page.route(`**${apiStackPath(stack)}/**`, route => { lifecycle.push(route.request().url()); return route.abort(); });
    await page.route(`**${webStackPath(stack)}/host/plan`, route => {
      planned.push(route.request().postData());
      return route.fulfill({ contentType: 'text/html', body: review(action) });
    });
    // A container read would put the fixture's own state back.
    await page.route(`**${webStackPath(stack)}/containers`, route => route.fulfill({ contentType: 'text/html', body: '' }));
    await page.goto(new URL(stackPath(stack), base).href);
    // Everything runs in the fixture, where Start is off: tell the page that a part does.
    await page.evaluate(() => { document.getElementById('stack-state').innerHTML = '<span data-observed data-total="2" data-up="1">1 of 2 running</span>'; });
    const button = page.locator(`#host-${action}-button`);
    await expect(button).not.toHaveAttribute('aria-disabled');
    await button.focus();
    await page.keyboard.press('Enter');
    await expect(page.locator('#plan-result [data-host-review]')).toBeVisible();
    await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
    expect(planned).toHaveLength(1);
    expect(new URLSearchParams(planned[0]).get('action')).toBe(action);
    if (action === 'teardown') await expect(page.locator('#plan-result input[name=confirm]')).toBeVisible();
    await expect(button).toBeEnabled();
    expect(lifecycle).toEqual([]);
  });
}

for (const outcome of ['an unterminated stream', 'network loss']) {
  test(`${outcome} while a down is applied leaves the outcome unknown and is not sent again`, async ({ page }) => {
    let applies = 0;
    await page.route(`**${webStackPath(stack)}/host/plan`, route => route.fulfill({ contentType: 'text/html', body: review('down') }));
    await page.route(`**${webStackPath(stack)}/host/apply`, route => {
      applies++;
      if (outcome === 'network loss') return route.abort();
      return route.fulfill({ headers: { 'Content-Type': 'text/plain', 'X-Brine-Host-Apply': 'sent' }, body: 'Synthetic progress without a terminal result\n' });
    });
    await page.route(`**${webStackPath(stack)}/host/status**`, route => route.fulfill({
      contentType: 'text/html', body: parts.record('unknown', 'Down outcome not known'),
    }));
    await page.goto(new URL(stackPath(stack), base).href);
    await page.locator('#host-down-button').click();
    await page.locator('[data-host-apply-button]').click();
    await expect(parts.line(page).locator('[data-host-outcome]')).toHaveText('Down outcome not known');
    await expect(parts.line(page)).toHaveAttribute('data-level', 'unknown');
    await expect(page.locator('[data-host-apply]')).toHaveCount(0);
    expect(applies).toBe(1);
  });
}
