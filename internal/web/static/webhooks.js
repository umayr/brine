(() => {
  'use strict';
  const $ = s => document.querySelector(s),
    view = $('#hooks-view'),
    dialog = $('#hooks-dialog'),
    status = $('#hooks-status');
  if (!view) return;
  const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);
  const base = '/api/webhooks';
  let data = null,
    available = false,
    pending = false,
    timer = 0,
    paused = false,
    dialogGeneration = 0,
    loadGeneration = 0,
    viewGeneration = 0,
    unresolvedGeneration = 0,
    unresolvedRows = [],
    recoveryManage = false;
  const route = () => location.hash.slice(1) || 'outgoing';
  const actionName = a => (a === 'git-push' ? 'Git push' : a === 'git-sync' ? 'Git sync' : a === 'auto-update' ? 'updates by itself' : a);
  const hookURL = id => location.origin + '/hooks/' + id;
  const forgeHelp =
    'In the repository: Settings → Webhooks → Add webhook (GitHub), or Add Webhook → Forgejo or Gitea. Paste the URL and secret, set Content type to application/json and send push events only.';
  const action = (text, name, id = '', primary = false) =>
    `<button type="button" class="ui-button ui-button-${primary ? 'primary' : 'ghost'} ui-button-sm" data-hook="${name}" data-id="${esc(id)}">${esc(text)}</button>`;
  const badge = state => {
    const tone = ['delivered', 'completed', 'success', 'enabled'].includes(state)
      ? 'ok'
      : ['pending', 'sending', 'running', 'accepted', 'expired'].includes(state)
        ? 'warn'
        : ['exhausted', 'failure', 'rejected'].includes(state)
          ? 'err'
          : ['paused', 'disabled'].includes(state)
            ? 'neutral'
            : 'unknown';
    const kind = { ok: 'ok', warn: 'waiting', err: 'wrong', neutral: 'off', unknown: 'unknown' }[tone];
    return `<span class="ui-state ui-state-${tone}"><span class="ui-mark ui-mark-${kind}" aria-hidden="true"></span><span class="ui-word ui-word-${kind}">${esc(state || 'unavailable')}</span></span>`;
  };
  function stamp(value) {
    const date = new Date(value);
    if (!Number.isFinite(date.getTime())) return 'Unavailable';
    const mins = Math.max(0, Math.floor((Date.now() - date) / 60000));
    const label =
      mins < 1 ? 'just now' : mins < 60 ? `${mins} min ago` : mins < 1440 ? `${Math.floor(mins / 60)} hours ago` : `${Math.floor(mins / 1440)} days ago`;
    return `<button type="button" class="hooks-text hooks-time" data-hook="time" data-id="${esc(value)}" title="${esc(date.toLocaleString())}">${label}</button>`;
  }
  async function api(path = '/', method = 'GET', body) {
    const controller = new AbortController(),
      timeout = setTimeout(() => controller.abort(), 15000);
    try {
      const headers = { Accept: 'application/json' };
      if (method !== 'GET') {
        headers['Content-Type'] = 'application/json';
        headers['X-CSRF-Token'] = $('meta[name=csrf-token]')?.content || '';
      }
      const response = await fetch(base + path, {
        method,
        headers,
        credentials: 'same-origin',
        signal: controller.signal,
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });
      let result = {};
      if (response.status !== 204) {
        try {
          result = await response.json();
        } catch {
          throw new Error('Configuration could not be read. Sign in again or refresh.');
        }
      }
      if (!response.ok) throw new Error(result.error || 'Webhook request unavailable');
      return result;
    } catch (e) {
      if (e.name === 'AbortError') throw new Error('Request timed out. Its outcome may be unknown. Refresh before trying again.');
      throw e;
    } finally {
      clearTimeout(timeout);
    }
  }
  function show(title, body) {
    dialogGeneration++;
    $('#hooks-dialog-title').textContent = title;
    $('#hooks-dialog-body').innerHTML = body;
    if (!dialog.open) dialog.showModal();
    schedule();
  }
  function hide() {
    dialogGeneration++;
    $('#hooks-dialog-body').replaceChildren();
    dialog.close();
  }
  dialog.addEventListener('cancel', () => {
    dialogGeneration++;
    $('#hooks-dialog-body').replaceChildren();
  });
  dialog.addEventListener('close', () => {
    if (dialog.open) return;
    if ($('#hooks-dialog-body').hasChildNodes()) dialogGeneration++;
    dialog.querySelectorAll('input[type=password]').forEach(i => (i.value = ''));
    $('#hooks-dialog-body').replaceChildren();
    schedule();
  });
  $('#hooks-dialog-close').onclick = hide;
  function secret(key, trigger, identity = '', push = false) {
    show(
      push ? 'Add this webhook to your forge' : 'Save this signing secret',
      `<p>Integration: <strong>${esc(identity)}</strong></p><p>${push ? 'This secret is shown only now.' : 'This key is shown only now. Store it securely at the receiver. Brine signs with the UTF-8 bytes of this exact text, not hex-decoded bytes.'}</p><label class="hooks-field"><span>Signing secret</span><input id="hooks-secret" type="password" readonly autocomplete="off" value="${esc(key)}"></label>${action('Reveal', 'reveal')}${trigger ? `<p class="hooks-note">Trigger URL: <code>${esc(hookURL(trigger))}</code><br>${push ? esc(forgeHelp) : 'POST signed JSON <code>{"id":"your-unique-request-id"}</code>.'} Acceptance is not execution success.</p>` : ''}<p class="hooks-note">Retired keys and old queued deliveries are cancelled. Already admitted in-flight requests may finish.</p>${action('Done', 'close')}`,
    );
  }
  function savedSecret(key, trigger, destination, identity, push = false) {
    if (destination) {
      history.replaceState(null, '', '#' + destination);
      viewGeneration++;
      render();
    }
    secret(key, trigger, identity, push);
  }
  async function unresolvedPage(cursor = '') {
    const generation = ++unresolvedGeneration,
      nav = viewGeneration;
    recoveryManage = false;
    unresolvedRows = [];
    view.setAttribute('aria-busy', 'true');
    document.querySelectorAll('#hooks-tabs a').forEach(a => {
      if (a.hash === '#incoming') a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
    });
    view.innerHTML =
      heading('Unresolved requests', 'Blocking records remain discoverable after trigger deletion. Ordered by stable request identity.') +
      '<p>Reading unresolved requests…</p>';
    try {
      const result = await api('/requests?unresolved=1&cursor=' + encodeURIComponent(cursor));
      if (generation !== unresolvedGeneration || nav !== viewGeneration || !route().startsWith('unresolved')) return;
      unresolvedRows = result.requests;
      recoveryManage = result.can_manage === true;
      view.innerHTML =
        '<a class="hooks-back" href="#incoming">← Incoming triggers</a>' +
        heading('Unresolved requests', 'Accepted/running requests may still execute. Unknown requests require inspection; no automatic replay.') +
        requestTable(unresolvedRows, true) +
        (result.next_cursor
          ? `<a class="ui-button ui-button-outline" href="#unresolved/${encodeURIComponent(result.next_cursor)}">Next unresolved requests</a>`
          : '');
    } catch (e) {
      if (generation === unresolvedGeneration && nav === viewGeneration) view.innerHTML = empty('Unresolved requests unavailable', esc(e.message));
    } finally {
      if (generation === unresolvedGeneration && nav === viewGeneration) view.setAttribute('aria-busy', 'false');
    }
  }
  async function load(force = false) {
    if (pending && !force) return;
    if (route().startsWith('unresolved')) return unresolvedPage(route().split('/')[1] || '');
    const generation = ++loadGeneration;
    view.setAttribute('aria-busy', 'true');
    try {
      const result = await api();
      if (generation !== loadGeneration) return;
      data = result;
      available = true;
      status.textContent = '';
      $('.hooks-topline p').textContent =
        `Instance-wide configuration · Delivery worker: ${data.health?.delivery || 'unavailable'} · Trigger worker: ${data.health?.incoming || 'unavailable'} · Runtime observations: ${data.health?.observations || 'unavailable'}`;
      render();
    } catch (e) {
      if (generation !== loadGeneration) return;
      available = false;
      status.textContent = e.message;
      view.innerHTML =
        '<section class="hooks-empty"><h2>Webhook configuration unavailable</h2><p>Unavailable is not empty. Existing endpoints or requests may still exist. Refresh before recreating configuration or repeating an action.</p>' +
        action('Try again', 'refresh') +
        '<p><a href="#unresolved">View unresolved requests independently</a></p></section>';
    } finally {
      if (generation === loadGeneration) view.setAttribute('aria-busy', 'false');
      schedule();
    }
  }
  function schedule() {
    clearTimeout(timer);
    let prefs = { enabled: true, interval: 5 };
    try {
      const p = JSON.parse(localStorage.getItem('brine-live-updates'));
      if (typeof p?.enabled === 'boolean') prefs.enabled = p.enabled;
      if ([5, 10, 30, 60].includes(p?.interval)) prefs.interval = p.interval;
    } catch {}
    if (
      !paused &&
      prefs.enabled &&
      document.visibilityState === 'visible' &&
      !dialog.open &&
      !pending &&
      !['endpoint', 'trigger', 'unresolved'].includes(route().split('/')[0]) &&
      !view.contains(document.activeElement)
    )
      timer = setTimeout(load, prefs.interval * 1000);
  }
  function heading(title, text, button = '') {
    return `<div class="hooks-heading"><div><h2>${title}</h2><p>${text}</p></div>${button}</div>`;
  }
  function empty(title, text) {
    return `<section class="hooks-empty"><h2>${title}</h2><p>${text}</p></section>`;
  }
  function render() {
    if (!available || !data) return;
    const r = route(),
      section = r.startsWith('endpoint') ? 'outgoing' : r.startsWith('trigger') || r.startsWith('unresolved') ? 'incoming' : r;
    document.querySelectorAll('#hooks-tabs a').forEach(a => {
      if (a.hash === '#' + section) a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
    });
    if (r.startsWith('unresolved')) return unresolvedPage(r.split('/')[1] || '');
    if (r.startsWith('endpoint')) return endpointForm(r.split('/')[1]);
    if (r.startsWith('trigger')) return triggerForm(r.split('/')[1]);
    const manage = data.can_manage;
    if (section === 'catalog') {
      const groups = new Map();
      for (const event of data.catalog) {
        const key = event.split('.')[0];
        if (!groups.has(key)) groups.set(key, []);
        groups.get(key).push(event);
      }
      view.innerHTML =
        heading('One vocabulary for every integration', 'Version 1 · Events preserve reported outcomes, including unknown.') +
        '<div class="hooks-note">A source Restore is not deployment or data recovery. Connectivity is Brine’s observation, not workload health. Runtime events require an authoritative transition observation.</div><div class="hooks-catalog">' +
        [...groups].map(([name, events]) => `<section><h3>${esc(name)}</h3>${events.map(e => `<code>${esc(e)}</code>`).join('')}</section>`).join('') +
        '</div>';
      return;
    }
    if (section === 'deliveries') {
      view.innerHTML =
        heading('Delivery history', 'Delivery is independent of the reported lifecycle outcome. Latest 200 records.') + deliveryTable(data.deliveries);
      return;
    }
    if (section === 'incoming') {
      view.innerHTML =
        heading(
          'Let trusted tools request an action',
          'Each trigger grants one action on one stack and execution target.',
          manage ? action('+ Create trigger', 'new-trigger', '', true) : '',
        ) +
        '<div class="hooks-note"><strong>These URLs grant permission to request an action.</strong><br>HMAC authentication, replay protection, and existing admission apply. Accepted does not mean executed. Unknown outcomes keep the binding blocked until inspected.</div>' +
        (data.triggers.length
          ? triggerTable(manage)
          : empty('No incoming triggers', 'Create an explicitly scoped integration. No action is exposed automatically.')) +
        heading('Recent requests', 'Unknown requests are not automatically retried.') +
        damagedNote(data.damaged_requests) +
        '<p><a class="ui-button ui-button-outline" href="#unresolved">View all unresolved requests</a></p>' +
        requestTable();
      return;
    }
    view.innerHTML =
      heading(
        'Send events to your tools',
        'Choose what to send, where it goes, and which stacks it covers.',
        manage ? action('+ Add endpoint', 'new-endpoint', '', true) : '',
      ) +
      (data.endpoints.length
        ? endpointTable(manage)
        : empty('Your next connection starts here', 'Add an HTTPS receiver. No stack action is run by configuring an endpoint.')) +
      heading('Recent deliveries', 'Latest events across destinations') +
      deliveryTable(data.deliveries.slice(0, 5));
  }
  function endpointTable(manage) {
    return `<div class="hooks-scroll" tabindex="0" role="region" aria-label="Outgoing webhook endpoints"><table class="ui-table hooks-cards"><thead><tr><th scope="col">Name</th><th scope="col">Events</th><th scope="col">Last delivery</th><th scope="col">State</th><th scope="col"><span class="sr-only">Actions</span></th></tr></thead><tbody>${data.endpoints
      .map(ep => {
        const last = data.deliveries.find(d => d.endpoint_id === ep.id);
        return `<tr><td class="ui-cell-name hooks-name"><strong>${esc(ep.name)}</strong><span class="ui-cell-sub hooks-url" title="${esc(ep.url)}">${esc(ep.url)}</span></td><td data-l="" class="ui-cell-muted">${ep.events.length} event${ep.events.length === 1 ? '' : 's'}<span class="ui-cell-sub">${ep.stacks.length ? ep.stacks.map(stackLabel).map(esc).join(', ') : 'All stacks · includes future stacks'} · HMAC-SHA256</span></td><td data-l="Last delivery" class="ui-cell-muted">${last ? `${esc(last.event.type)} ${badge(last.status)}<span class="ui-cell-sub">${last.http_status ? `HTTP ${last.http_status}` : 'No HTTP response'} · ${stamp(last.updated_at)}</span>` : 'Never delivered'}</td><td class="ui-cell-state">${badge(ep.enabled ? 'enabled' : 'paused')}</td><td class="hooks-row-actions"><div class="hooks-actions">${manage ? action('Edit', 'edit-endpoint', ep.id) + action('Send test', 'test', ep.id) + action(ep.enabled ? 'Pause' : 'Enable', 'toggle-endpoint', ep.id) + action('Rotate secret', 'rotate-endpoint', ep.id) + action('Delete', 'delete-endpoint', ep.id) : ''}<a href="#deliveries">View delivery history →</a></div></td></tr>`;
      })
      .join('')}</tbody></table></div>`;
  }
  function triggerTable(manage) {
    return `<div class="hooks-scroll" tabindex="0" role="region" aria-label="Incoming webhook triggers"><table class="ui-table hooks-cards"><thead><tr><th scope="col">Name</th><th scope="col">Rule</th><th scope="col">Expires</th><th scope="col">State</th><th scope="col"><span class="sr-only">Actions</span></th></tr></thead><tbody>${data.triggers.map(t => `<tr><td class="ui-cell-name hooks-name"><strong>${esc(t.name)}</strong><span class="ui-cell-sub hooks-url">${esc(bindingLabel(t))} · ${esc(actionName(t.action))}</span>${t.action === 'git-push' ? `<span class="ui-cell-sub hooks-url">${esc(hookURL(t.id))}</span>` : ''}</td><td data-l="Rule" class="ui-cell-muted">${t.schedule ? (t.until ? `${esc(t.steps.join(', '))} · ${esc(t.days.join(', '))} ${esc(t.schedule.at)}–${esc(t.until)} · ${esc(t.schedule.zone)}` : `Daily ${esc(t.schedule.at)} · ${esc(t.schedule.zone)}`) : `HMAC-SHA256 · ${t.requests_per_minute}/minute`}</td><td data-l="Expires" class="ui-cell-muted">${t.no_end_date ? 'Never' : esc(new Date(t.expires_at).toLocaleDateString())}</td><td class="ui-cell-state">${badge(stackGone(t) ? 'stack deleted' : expired(t) ? 'expired' : t.enabled ? 'enabled' : 'disabled')}</td><td class="hooks-row-actions"><div class="hooks-actions">${manage ? (stackGone(t) ? '' : t.action === 'backup' ? (data.stack_names?.[t.stack_id] ? `<a class="ui-button ui-button-ghost ui-button-xs" href="/stacks/${encodeURIComponent(data.stack_names[t.stack_id])}?tab=backups">Backups</a>` : '') : t.action === 'auto-update' ? (data.stack_names?.[t.stack_id] ? `<a class="ui-button ui-button-ghost ui-button-xs" href="/stacks/${encodeURIComponent(data.stack_names[t.stack_id])}">Stack</a>` : '') : action('Edit', 'edit-trigger', t.id) + (expired(t) ? '' : action(t.enabled ? 'Disable' : 'Enable', 'toggle-trigger', t.id)) + (t.schedule ? '' : action('Rotate secret', 'rotate-trigger', t.id))) + action('Delete', 'delete-trigger', t.id) : ''}</div></td></tr>`).join('')}</tbody></table></div>`;
  }
  function expired(t) {
    return data.expired_triggers.includes(t.id);
  }
  function damagedNote(n) {
    return n
      ? `<p class="hooks-note" role="status">${n === 1 ? '1 damaged request record was' : `${n} damaged request records were`} set aside. ${n === 1 ? 'It' : 'They'} will not run.</p>`
      : '';
  }
  function stackGone(t) {
    return !!data.deleted_stack_triggers?.includes(t.id);
  }
  function bindingLabel(t) {
    if (stackGone(t)) return 'Stack no longer exists';
    const found = data.options.find(o => o.stack_id === t.stack_id && o.target_id === t.target_id);
    return found ? `${found.stack_name} → ${found.target_name}` : `${t.stack_id} → ${t.target_id} (identity unavailable)`;
  }
  function stackLabel(id) {
    return data.options.find(o => o.stack_id === id)?.stack_name || data.stack_names?.[id] || id;
  }
  function deliveryTable(rows) {
    if (!rows.length) return empty('No deliveries yet', 'No delivery receipt has been recorded. A test delivery verifies connectivity, not execution.');
    return `<div class="hooks-scroll" tabindex="0" role="region" aria-label="Webhook delivery history"><table class="ui-table hooks-cards"><thead><tr><th scope="col">Event / Stack</th><th scope="col">Destination</th><th scope="col">Reported outcome</th><th scope="col">Delivery</th><th scope="col">Time</th></tr></thead><tbody>${rows.map(d => `<tr><td class="ui-cell-name"><button class="hooks-text" data-hook="delivery" data-id="${esc(d.id)}">${esc(d.event.type)}</button><span class="ui-cell-sub">${esc(d.event.stack.name || d.event.stack.id || 'No stack')} · ${esc(d.event.action)}</span></td><td data-l="To" class="ui-cell-muted">${esc(data.endpoints.find(e => e.id === d.endpoint_id)?.name || 'Deleted endpoint')}</td><td data-l="Outcome">${badge(d.event.outcome || 'not reported')}</td><td data-l="Delivery">${badge(d.status)}<span class="ui-cell-sub">${d.http_status ? 'HTTP ' + d.http_status : esc(d.error_category || 'No response yet')}</span></td><td data-l="" class="ui-cell-muted">${stamp(d.updated_at)}</td></tr>`).join('')}</tbody></table></div>`;
  }
  function requestTable(rows = data?.requests || [], recovery = false) {
    if (!rows.length)
      return recovery
        ? empty('No unresolved requests', 'No blocking records on this page. Completed request history is separate.')
        : empty('No incoming requests', 'No acceptance record is available yet.');
    return `<div class="hooks-scroll" tabindex="0" role="region" aria-label="Incoming webhook requests"><table class="ui-table hooks-cards"><thead><tr><th scope="col">Request</th><th scope="col">Trigger</th><th scope="col">State / outcome</th><th scope="col">Updated</th><th scope="col">Next step</th></tr></thead><tbody>${rows.map(r => `<tr><td class="ui-cell-name">${esc(r.idempotency_key)}<span class="ui-cell-sub">${esc(r.operation_id || r.id)}</span></td><td data-l="Trigger" class="ui-cell-muted">${esc((available ? data?.triggers.find(t => t.id === r.trigger_id)?.name || (r.binding?.step ? `Run ${r.binding.name}` : null) : null) || (available && data ? 'Retired trigger' : 'Trigger label unavailable'))}</td><td class="ui-cell-state">${badge(r.status)}<span class="ui-cell-sub">${esc(r.outcome || 'Not reported')} · ${esc(r.reason)}</span></td><td data-l="Updated" class="ui-cell-muted">${stamp(r.updated_at)}</td><td>${(recovery ? recoveryManage : data?.can_manage) && r.status === 'unknown' ? action('Review inspection', 'resolve', r.id) : '—'}</td></tr>`).join('')}</tbody></table></div>`;
  }
  function field(label, name, value = '', attrs = '', hint = '') {
    return `<label class="hooks-field"><span id="hooks-label-${name}">${label}</span><input class="ui-input" name="${name}" aria-labelledby="hooks-label-${name}" ${hint ? `aria-describedby="hooks-hint-${name}"` : ''} value="${esc(value)}" ${attrs}>${hint ? `<small id="hooks-hint-${name}">${hint}</small>` : ''}</label>`;
  }
  const pendingMessage = 'Another configuration save is pending. Your draft is retained; wait before submitting.';
  function syncPendingForm() {
    const button = view.querySelector('#hooks-form button[type=submit]'),
      error = $('#hooks-form-error');
    if (!button) return;
    if (pending && !button.disabled) {
      button.dataset.pendingWait = 'true';
      button.disabled = true;
      if (error) BrineUI.tell(error, pendingMessage);
    } else if (!pending && button.dataset.pendingWait) {
      button.disabled = false;
      delete button.dataset.pendingWait;
      if (error?.textContent === pendingMessage) error.textContent = '';
    }
  }
  function endpointForm(id) {
    const ep = data.endpoints.find(e => e.id === id);
    if (id && !ep) {
      view.innerHTML = empty('Endpoint unavailable', 'Refresh to read its current configuration.');
      return;
    }
    const stacks = [...new Map(data.options.map(o => [o.stack_id, o])).values()];
    for (const sid of ep?.stacks || []) if (!stacks.some(s => s.stack_id === sid)) stacks.push({ stack_id: sid, stack_name: sid });
    view.innerHTML =
      '<a class="hooks-back" href="#outgoing">← Outgoing notifications</a>' +
      heading(ep ? 'Edit endpoint' : 'Add endpoint', 'Send only the lifecycle metadata this receiver needs.') +
      `<div class="hooks-form-layout"><form id="hooks-form" data-kind="endpoint" data-id="${esc(id || '')}"><section class="hooks-form-section"><h3>Destination</h3>${field('Name', 'name', ep?.name, 'required maxlength="100"')}${field('Destination URL', 'url', ep?.url, 'required type="url" pattern="https://.*"', 'HTTPS only. No embedded credentials or query-string tokens. Private receivers need explicit operator configuration.')}</section><section class="hooks-form-section"><h3>Scope</h3><label class="hooks-field"><span>Stacks</span><select name="scope"><option value="all">All stacks, including future stacks</option><option value="selected" ${ep?.stacks.length ? 'selected' : ''}>Selected stack identities only</option></select></label><div class="hooks-checks" id="hooks-stack-selection" ${ep?.stacks.length ? '' : 'hidden'}>${stacks.map(s => `<label><input type="checkbox" name="stack" value="${esc(s.stack_id)}" ${ep?.stacks.includes(s.stack_id) ? 'checked' : ''}>${esc(s.stack_name)}</label>`).join('') || '<p>No stack identities are available.</p>'}</div></section><section class="hooks-form-section"><h3>Events</h3><div class="hooks-checks">${data.catalog.map(e => `<label><input type="checkbox" name="event" value="${esc(e)}" ${ep?.events.includes(e) ? 'checked' : ''}>${esc(e)}</label>`).join('')}</div></section><section class="hooks-form-section"><h3>Signing & delivery</h3><p class="hooks-hint">A unique HMAC key is shown after creation. URL changes generate a new key and cancel old queued payloads. Redelivery never reruns an operation.</p><p class="hooks-check-row"><label><input type="checkbox" name="enabled" ${!ep || ep.enabled ? 'checked' : ''}> Enable endpoint</label></p></section><div id="hooks-form-error" role="alert"></div><div class="hooks-form-footer"><a href="#outgoing" class="ui-button ui-button-ghost">Cancel</a><button class="ui-button ui-button-primary" type="submit">Save endpoint</button></div></form><aside class="hooks-aside"><h3>Independent of execution</h3><p>Events are queued durably and delivered at least once. Receivers should deduplicate by event ID.</p><div class="hooks-note">Delivery failure does not mean deployment failure. Unknown remains unknown.</div><p>Signing secrets never appear in delivery history or GET responses.</p></aside></div>`;
    view.querySelector('[name=scope]').onchange = e => ($('#hooks-stack-selection').hidden = e.target.value !== 'selected');
    $('#hooks-form').onsubmit = submitForm;
    syncPendingForm();
  }
  function triggerForm(id) {
    const t = data.triggers.find(t => t.id === id);
    if (id && !t) {
      view.innerHTML = empty('Trigger unavailable', 'Refresh its current state.');
      return;
    }
    const missingBinding = t && !data.options.some(o => o.stack_id === t.stack_id && o.target_id === t.target_id);
    const options =
      (missingBinding ? '<option value="" disabled selected>Saved binding unavailable — explicitly choose replacement</option>' : '') +
      data.options
        .map(
          (o, i) =>
            `<option value="${i}" ${o.stack_id === t?.stack_id && o.target_id === t?.target_id ? 'selected' : ''}>${esc(o.stack_name)} → ${esc(o.target_name)}</option>`,
        )
        .join('');
    view.innerHTML =
      '<a class="hooks-back" href="#incoming">← Incoming triggers</a>' +
      heading(t ? 'Edit trigger' : 'Create trigger', 'Grant one action, not unrestricted API access.') +
      (data.options_partial
        ? '<p class="hooks-note" role="status">Some target choices are unavailable. Only verified eligible choices are shown; refresh before assuming an omitted target has no capability.</p>'
        : '') +
      `<div class="hooks-form-layout"><form id="hooks-form" data-kind="trigger" data-id="${esc(id || '')}"><section class="hooks-form-section"><h3>Identity & permission</h3>${field('Name', 'name', t?.name, 'required maxlength="100"')}<label class="hooks-field"><span id="hooks-binding-label">Stack / execution target</span><select required name="binding" id="hooks-binding" aria-labelledby="hooks-binding-label" ${options ? '' : 'disabled'}>${options || `<option>${data.options_available ? 'No eligible binding is available' : 'Target choices unavailable'}</option>`}</select><small>Choices use stable stack and target identities, not names alone.</small></label><label class="hooks-field"><span id="hooks-action-label">Allowed action</span><select required name="action" id="hooks-action" aria-labelledby="hooks-action-label"></select></label><div class="hooks-note" id="hooks-permission"></div></section><section class="hooks-form-section"><h3>Authentication & limits</h3><p class="hooks-hint">HMAC-SHA256 · Timestamp validation · Durable idempotency</p>${field('Requests per minute', 'limit', t?.requests_per_minute || 5, 'type="number" min="1" max="60" required')}${!t || t.schedule ? `<fieldset><legend>Daily schedule</legend>${field('Local time', 'schedule_at', t?.schedule?.at || '', 'type="time" ' + (t ? 'required' : ''), 'Set a time to run daily instead of accepting signed HTTP requests. No catch-up after downtime.')}${field('Time zone', 'schedule_zone', t?.schedule?.zone || 'UTC', 'maxlength="100"', 'Use an IANA zone such as Europe/London.')}</fieldset>` : ''}${field('End date', 'expiry', t?.expires_at ? new Date(t.expires_at).toISOString().slice(0, 16) : '', 'type="datetime-local"', 'In UTC. Leave empty for no end date.')}<label><input type="checkbox" name="enabled" ${!t || t.enabled ? 'checked' : ''}> Enable trigger</label></section><div id="hooks-form-error" role="alert"></div><div class="hooks-form-footer"><a href="#incoming" class="ui-button ui-button-ghost">Cancel</a><button type="submit" aria-describedby="hooks-form-error" class="ui-button ui-button-primary" ${options ? '' : 'disabled'}>Review trigger</button></div></form><aside class="hooks-aside"><h3>Acceptance ≠ execution</h3><p>Admission, source protection, target capabilities, and approval rules still apply. A request can wait for review or be rejected.</p><div class="hooks-note">No shell commands, secret mutations, target overrides, Restore, destructive teardown, or approval bypass.</div></aside></div>`;
    const update = () => {
      const selected = $('#hooks-action').value || t?.action;
      const binding = $('#hooks-binding').value,
        opt = binding === '' ? null : data.options[Number(binding)];
      const missingAction = t && !opt?.actions.includes(selected);
      $('#hooks-action').innerHTML =
        (missingAction ? '<option value="" disabled selected>Saved action unavailable — explicitly choose replacement</option>' : '') +
        (opt?.actions || [])
          .filter(a => !(t?.schedule && a === 'git-push'))
          .map(a => `<option value="${esc(a)}" ${a === selected ? 'selected' : ''}>${esc(actionName(a))}</option>`)
          .join('');
      const chosen = $('#hooks-action').value,
        push = chosen === 'git-push';
      const time = $('#hooks-form [name="schedule_at"]');
      if (time) {
        time.required = Boolean(t?.schedule);
        time.closest('fieldset').hidden = push;
        if (push) time.value = '';
      }
      const fetches =
        chosen === 'update'
          ? ' Update pulls newer images, saves data as a review would, then deploys, with the stack’s rollback setting.'
          : chosen === 'deploy'
            ? ' Deploy does not fetch newer images, unless the recipe’s pull policy is always. Choose update for that.'
            : '';
      $('#hooks-permission').textContent = !opt
        ? 'Target capabilities are unavailable. No permission can be granted.'
        : push
          ? `A push to this stack's repository and branch runs its Git auto-deploy on ${opt.target_name}. ${forgeHelp}`
          : `This trigger may request ${actionName(chosen)} for ${opt.stack_name} on ${opt.target_name}. It grants no other action. Existing review rules apply.${fetches}`;
    };
    $('#hooks-binding').onchange = update;
    $('#hooks-action').onchange = update;
    update();
    $('#hooks-form').onsubmit = submitForm;
    syncPendingForm();
  }
  async function mutate(path, method, body, onSuccess) {
    if (pending) return;
    const nav = viewGeneration,
      modal = dialogGeneration,
      buttons = [
        ...view.querySelectorAll(
          '#hooks-form input:not(:disabled),#hooks-form select:not(:disabled),#hooks-form textarea:not(:disabled),#hooks-form button:not(:disabled)',
        ),
      ];
    pending = true;
    loadGeneration++;
    clearTimeout(timer);
    buttons.forEach(b => (b.disabled = true));
    status.textContent = 'Saving…';
    try {
      const result = await api(path, method, body);
      if (nav !== viewGeneration || modal !== dialogGeneration || paused) {
        status.textContent = 'Configuration updated. A late signing key was not displayed after navigation; rotate it from the intended integration if needed.';
        return;
      }
      await load(true);
      status.textContent = 'Configuration updated.';
      if (onSuccess && nav === viewGeneration && modal === dialogGeneration && !paused) onSuccess(result);
      else if (onSuccess)
        status.textContent = 'Configuration updated. A late signing key was not displayed after navigation; rotate it from the intended integration if needed.';
    } catch (e) {
      status.textContent = e.message;
      if (nav === viewGeneration) {
        const box = $('#hooks-form-error');
        if (box) BrineUI.tell(box, e.message);
      }
    } finally {
      pending = false;
      buttons.forEach(b => (b.disabled = false));
      syncPendingForm();
      schedule();
    }
  }
  function confirm(title, message, run, inspection = false) {
    show(
      title,
      `<p>${esc(message)}</p>${inspection ? '<p class="hooks-note">Inspect the exact target operation and confirm that no conflicting execution remains. This only releases Brine’s block; it does not restore data, retry, approve, or change the reported outcome.</p><label><input type="checkbox" id="hooks-inspected"> I independently inspected the target and confirmed it is safe to release this binding.</label>' : ''}<div class="hooks-form-footer">${action('Cancel', 'close')}<button type="button" id="hooks-confirm" class="ui-button ui-button-primary" ${inspection ? 'disabled' : ''}>Confirm</button></div>`,
    );
    if (inspection) $('#hooks-inspected').onchange = e => ($('#hooks-confirm').disabled = !e.target.checked);
    $('#hooks-confirm').onclick = () => {
      hide();
      run();
    };
  }
  function submitForm(event) {
    event.preventDefault();
    if (pending) {
      status.textContent = pendingMessage;
      return;
    }
    const form = event.target,
      d = new FormData(form),
      id = form.dataset.id;
    if (form.dataset.kind === 'endpoint') {
      const old = data.endpoints.find(e => e.id === id);
      const events = d.getAll('event'),
        stacks = d.get('scope') === 'all' ? [] : d.getAll('stack');
      if (!events.length || (d.get('scope') === 'selected' && !stacks.length)) {
        BrineUI.tell($('#hooks-form-error'), 'Select at least one event and, for selected scope, one stack.');
        return;
      }
      const value = { ...(old || {}), name: d.get('name'), url: d.get('url'), events, stacks, enabled: d.has('enabled') };
      const save = () =>
        mutate('/endpoints' + (id ? '/' + encodeURIComponent(id) : ''), id ? 'PUT' : 'POST', value, result => {
          if (result.secret) savedSecret(result.secret, null, 'outgoing', value.name);
          else location.hash = 'outgoing';
        });
      if (old && old.url !== value.url)
        confirm(
          'Change destination?',
          'This cancels old pending deliveries and generates a new signing key. Already in-flight deliveries may finish at the old destination.',
          save,
        );
      else save();
    } else {
      const opt = !d.get('binding') ? null : data.options[Number(d.get('binding'))];
      if (!opt || !opt.actions.includes(d.get('action'))) return;
      const old = data.triggers.find(t => t.id === id);
      const expiry = d.get('expiry') ? new Date(d.get('expiry') + 'Z') : null;
      if (expiry && !Number.isFinite(expiry.getTime())) return;
      const value = {
        ...(old || {}),
        name: d.get('name'),
        stack_id: opt.stack_id,
        target_id: opt.target_id,
        action: d.get('action'),
        schedule: d.get('schedule_at') ? { at: d.get('schedule_at'), zone: d.get('schedule_zone') } : undefined,
        requests_per_minute: Number(d.get('limit')),
        no_end_date: !expiry,
        expires_at: expiry?.toISOString(),
        enabled: d.has('enabled'),
      };
      confirm(
        'Review trigger permission',
        $('#hooks-permission').textContent +
          (value.schedule
            ? ` Run daily at ${value.schedule.at} (${value.schedule.zone}). No incoming URL. Changes cancel queued requests.`
            : ' Changes cancel queued requests; rebinding generates a new key.'),
        () =>
          mutate('/triggers' + (id ? '/' + encodeURIComponent(id) : ''), id ? 'PUT' : 'POST', value, result => {
            if (result.secret) savedSecret(result.secret, result.trigger.id, 'incoming', value.name, value.action === 'git-push');
            else location.hash = 'incoming';
          }),
      );
    }
  }
  async function delivery(id) {
    const d = data.deliveries.find(d => d.id === id);
    if (!d) return;
    show('Delivery details', '<p>Reading attempt history…</p>');
    const generation = dialogGeneration;
    try {
      const result = await api('/deliveries/' + encodeURIComponent(id) + '/attempts');
      if (!dialog.open || generation !== dialogGeneration) return;
      show(
        'Delivery details',
        `<dl><div><dt>Event</dt><dd>${esc(d.event.type)}</dd></div><div><dt>Delivery</dt><dd>${badge(d.status)}</dd></div><div><dt>Reported outcome</dt><dd>${esc(d.event.outcome || 'Not reported')}</dd></div><div><dt>Source / Target</dt><dd>${esc(d.event.source.kind || 'Unavailable')} / ${esc(d.event.target.name || d.event.target.id || 'Unavailable')}</dd></div></dl><div class="hooks-note">The receiver’s HTTP response does not establish the lifecycle outcome. Unknown execution is never automatically retried.</div><ul class="hooks-timeline">${result.attempts.map(a => `<li>Attempt ${a.number} · ${a.http_status ? 'HTTP ' + a.http_status : esc(a.error_category)}<small>${esc(new Date(a.at).toLocaleString())} · ${a.duration_ms} ms</small></li>`).join('') || '<li>No attempts yet</li>'}</ul><details><summary>Sanitized payload</summary><pre>${esc(JSON.stringify(d.event, null, 2))}</pre></details>${data.can_manage ? action('Redeliver', 'redeliver', id) : ''}`,
      );
    } catch (e) {
      if (!dialog.open || generation !== dialogGeneration) return;
      show('Attempt history unavailable', `<p>${esc(e.message)}</p>`);
    }
  }
  document.addEventListener('click', e => {
    const b = e.target.closest('[data-hook]');
    if (!b) return;
    const id = b.dataset.id,
      a = b.dataset.hook;
    const ep = data?.endpoints.find(x => x.id === id),
      t = data?.triggers.find(x => x.id === id);
    if (a === 'close') hide();
    if (a === 'refresh') load();
    if (a === 'time') show('Exact timestamp', `<p>${esc(new Date(id).toLocaleString())}</p><p>${esc(id)}</p>`);
    if (a === 'new-endpoint') location.hash = 'endpoint';
    if (a === 'edit-endpoint') location.hash = 'endpoint/' + id;
    if (a === 'new-trigger') location.hash = 'trigger';
    if (a === 'edit-trigger') location.hash = 'trigger/' + id;
    if (a === 'reveal') {
      const input = $('#hooks-secret');
      if (input) {
        input.type = input.type === 'password' ? 'text' : 'password';
        b.textContent = input.type === 'password' ? 'Reveal' : 'Hide';
      }
    }
    if (a === 'delivery') delivery(id);
    if (a === 'test')
      confirm('Send test event?', `Queue a synthetic webhook.test event for ${ep?.name}. This performs a real delivery, but no lifecycle operation.`, () =>
        mutate('/endpoints/' + id + '/test', 'POST', {}, () => {
          location.hash = 'deliveries';
          status.textContent = 'Test event queued. Inspect its delivery result; acceptance is not delivery success.';
        }),
      );
    if (a === 'redeliver')
      confirm(
        'Redeliver this event?',
        'The receiver may already have processed it. This creates another attempt with the same event ID and never reruns an operation.',
        () => mutate('/deliveries/' + id + '/redeliver', 'POST', {}),
      );
    if (a === 'toggle-endpoint' && ep) mutate('/endpoints/' + id, 'PUT', { ...ep, enabled: !ep.enabled });
    if (a === 'toggle-trigger' && t)
      confirm(
        t.enabled ? 'Disable trigger?' : 'Enable trigger?',
        'Existing admission applies. Disabling cancels queued requests; already admitted actions may finish.',
        () => mutate('/triggers/' + id, 'PUT', { ...t, enabled: !t.enabled }),
      );
    if (a === 'rotate-endpoint' && ep)
      confirm(
        'Rotate signing secret?',
        'Old queued deliveries are cancelled. Update the receiver with the new key. Already in-flight requests may finish.',
        () => mutate('/endpoints/' + id + '/rotate', 'POST', { version: ep.version }, r => secret(r.secret, null, ep.name)),
      );
    if (a === 'rotate-trigger' && t)
      confirm('Rotate trigger secret?', 'The old key stops accepting requests and queued grants are cancelled. Already admitted actions may finish.', () =>
        mutate('/triggers/' + id + '/rotate', 'POST', { version: t.version }, r => secret(r.secret, id, t.name, t.action === 'git-push')),
      );
    if (a === 'delete-endpoint' && ep)
      confirm('Delete endpoint?', `Stop future delivery to ${ep.name} and cancel queued payloads. History remains until retention expires.`, () =>
        mutate('/endpoints/' + id, 'DELETE', { version: ep.version }),
      );
    if (a === 'delete-trigger' && t)
      confirm('Delete trigger?', `Revoke ${t.name} and cancel queued requests. Admitted or uncertain execution is not undone.`, () =>
        mutate('/triggers/' + id, 'DELETE', { version: t.version }),
      );
    if (a === 'resolve') {
      const r = (route().startsWith('unresolved') ? unresolvedRows : data.requests).find(r => r.id === id);
      if (r)
        confirm(
          'Review target inspection',
          `Inspect Brine request ${r.id} (caller ID ${r.idempotency_key}), stack ${r.binding?.stack_id || 'UNAVAILABLE'}, target ${r.binding?.target_id || 'UNAVAILABLE'}, action ${r.binding?.action || 'UNAVAILABLE'}, operation ${r.operation_id || 'NOT REPORTED'}. State: ${r.status}; reported outcome: ${r.outcome || 'unavailable'}.`,
          () => mutate('/requests/' + id + '/resolve', 'POST', { expected_updated: r.updated_at, inspected: true }),
          true,
        );
    }
  });
  $('#hooks-refresh').onclick = () => load();
  window.addEventListener('hashchange', () => {
    viewGeneration++;
    unresolvedGeneration++;
    loadGeneration++;
    view.setAttribute('aria-busy', 'false');
    if (dialog.open) hide();
    status.textContent = '';
    if (route().startsWith('unresolved') || !available || !data) load(true);
    else render();
    schedule();
  });
  document.addEventListener('visibilitychange', schedule);
  window.addEventListener('storage', e => {
    if (e.key === 'brine-live-updates') schedule();
  });
  view.addEventListener('focusin', schedule);
  view.addEventListener('focusout', () => setTimeout(schedule, 0));
  window.addEventListener('pagehide', () => {
    viewGeneration++;
    unresolvedGeneration++;
    paused = true;
    clearTimeout(timer);
    if (dialog.open) hide();
    $('#hooks-dialog-body').replaceChildren();
  });
  window.addEventListener('pageshow', e => {
    paused = false;
    if (e.persisted && route().startsWith('unresolved')) load(true);
    schedule();
  });
  load();
})();
