// What each picture of shots.json opens and keeps. A picture gets a signed-in page
// and answers what to keep: `parts` (selectors or locators, their box with even
// space around it) or the `window`. Without either, what `main` holds.

/** The top bar and everything under it, down to the end of the content. */
const WITH_BAR = ['header', 'main > *'];

export const pictures = {
  dashboard: async ({ page }) => {
    await page.go('/');
    return { parts: WITH_BAR };
  },

  'stack-overview': async ({ page }) => {
    await page.go('/stacks/nas/monitoring');
    // The usage columns fill after the page.
    await page.getByText('MiB').first().waitFor();
    return {};
  },

  plan: async ({ page }) => {
    await page.go('/stacks/nas/media');
    await page.getByRole('button', { name: /^Plan/ }).first().click();
    await page.getByRole('button', { name: /^Apply to/ }).waitFor();
    await page.settle();
    return {};
  },

  editor: async ({ page }) => {
    await page.go('/stacks/nas/media/edit');
    const editor = page.locator('.cm-editor');
    const line = editor.locator('.cm-line', { hasText: 'memLimit = 384.mib' });
    await editor.locator('.cm-content').click();
    await page.keyboard.press('Control+Home');
    for (let i = 0; i < 40; i++) await page.keyboard.press('ArrowDown');
    await line.click();
    await page.keyboard.press('End');
    await page.keyboard.press('Enter');
    // Not half a line at the top edge of the editor.
    await page.locator('.cm-scroller').evaluate((scroller) => {
      const top = scroller.getBoundingClientRect().top;
      const first = [...scroller.querySelectorAll('.cm-line')].find((line) => line.getBoundingClientRect().top >= top);
      if (first) scroller.scrollTop += first.getBoundingClientRect().top - top;
    });
    // Half a word is a mistake until it is typed out: that is not the subject here.
    await page.addStyleTag({ content: '.ed-problems { visibility: hidden; }' });
    await page.keyboard.type('re', { delay: 80 });
    await page.locator('.cm-tooltip-autocomplete').waitFor();
    await page.waitForTimeout(600);
    return { parts: ['main > *', '.cm-tooltip'], keepFocus: true };
  },

  hosts: async ({ page }) => {
    await page.go('/hosts');
    for (const name of ['nas', 'pi']) await page.locator('main').getByRole('button', { name: new RegExp(`^${name}`) }).first().click();
    await page.settle();
    await page.waitForTimeout(1500);
    return {};
  },

  logs: async ({ page }) => {
    await page.go('/stacks/nas/rss?tab=logs');
    await page.getByText('Starting HTTP server').waitFor();
    return {};
  },
};
