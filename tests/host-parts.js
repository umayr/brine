// What a server answers about a plan and a request, with the hooks of partials/host-review.html and
// ui/host-record.html, for the tests that script the answers.
const id = 'a'.repeat(32);

const review = (stack, { button = 'Apply to this host', fields = '' } = {}) => `<section class="stack-plan stack-host-review" data-host-review data-stack="local/${stack}" data-request="${id}" data-changes="1">
  <h2 class="sr-only" tabindex="-1" data-plan-heading>Plan</h2>
  <form class="stack-host-apply" data-host-apply><input type="hidden" name="request" value="${id}">${fields}<div data-host-refusal role="status"></div>
  <button type="submit" data-host-apply-button><span>${button}</span></button><button type="button" data-host-discard>Discard</button></form></section>`;

const record = (level, words) => `<section class="stack-record" id="host-record-${id}" tabindex="-1" data-host-record="${id}" data-level="${level}" data-words="${words}">
  <div class="ui-alert ui-alert-${level}"><button type="button" class="ui-opens" aria-expanded="false" aria-controls="host-record-${id}-more"><b data-host-outcome>${words}</b></button></div>
  <div class="stack-record-more" id="host-record-${id}-more" hidden><div data-host-lines><pre data-host-log></pre></div></div></section>`;

// The answer to an apply that was sent, and the page's line about it.
const sent = { status: 200, headers: { 'Content-Type': 'text/plain', 'X-Brine-Host-Apply': 'sent' }, body: 'applying…\n' };
const line = page => page.locator('#stack-deploy [data-host-record]');

module.exports = { review, record, sent, line };
