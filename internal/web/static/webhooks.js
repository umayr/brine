(() => {
  "use strict";
  const $ = (s) => document.querySelector(s),
    view = $("#hooks-view"),
    dialog = $("#hooks-dialog"),
    status = $("#hooks-status"),
    health = $("#hooks-health");
  if (!view) return;
  // Why a hold refused a request, by its reason code.
  const holds = JSON.parse(view.dataset.holds || "{}");
  const esc = (v) =>
    String(v ?? "").replace(
      /[&<>"']/g,
      (c) =>
        ({
          "&": "&amp;",
          "<": "&lt;",
          ">": "&gt;",
          '"': "&quot;",
          "'": "&#39;",
        })[c],
    );
  const base = "/api/webhooks";
  const weekdays = { mon: "Monday", tue: "Tuesday", wed: "Wednesday", thu: "Thursday", fri: "Friday", sat: "Saturday", sun: "Sunday" };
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
  // The attempts of the deliveries that were opened, by delivery and its last change.
  const attempts = new Map(),
    opened = new Set();
  const route = () => location.hash.slice(1) || "outgoing";
  const actionName = (a) =>
    a === "git-push"
      ? "Git push"
      : a === "git-sync"
        ? "Git sync"
        : a === "auto-update"
          ? "updates by itself"
          : a;
  const eventName = (type) => data?.event_labels?.[type] || type;
  const hookURL = (id) => location.origin + "/hooks/" + id;
  const forgeHelp =
    "In the repository: Settings → Webhooks → Add webhook (GitHub), or Add Webhook → Forgejo or Gitea. Paste the address and the secret, set Content type to application/json and send push events only.";
  const action = (text, name, id = "", kind = "ghost", of = "") =>
    `<button type="button" class="ui-button ui-button-${kind}${kind === "primary" ? "" : " ui-button-sm"}" data-hook="${name}" data-id="${esc(id)}"${of ? ` aria-label="${esc(`${text} ${of}`)}"` : ""}>${esc(text)}</button>`;
  // The page's own parts, as their templates write them: ui/opens, ui/row, ui/copy, ui/state and ui/alert.
  const opens = (id, words, attrs = "") =>
    `<button type="button" class="ui-opens" aria-expanded="false" aria-controls="${id}" ${attrs}>${words}</button>`;
  const row = (label, id, control, help = "", group = false) =>
    `<div class="ui-field-row"><div class="ui-field-row-label">${group ? `<span id="${id}-label">${label}</span>` : `<label for="${id}">${label}</label>`}${help ? opens(`${id}-help`, `<span class="sr-only">${label}, help</span>`) : ""}</div>${help ? `<p class="ui-field-row-help" id="${id}-help" hidden>${help}</p>` : ""}<div class="ui-field-row-control">${control}</div></div>`;
  const input = (label, name, value = "", attrs = "", help = "") =>
    row(
      label,
      `hooks-${name}`,
      `<input class="ui-input" id="hooks-${name}" name="${name}" value="${esc(value)}" ${help ? `aria-describedby="hooks-${name}-help"` : ""} ${attrs}>`,
      help,
    );
  const checks = (label, id, name, choices) =>
    `<div class="set-checks" id="${id}" role="group" aria-label="${label}">${choices.map((c) => `<label><input type="checkbox" class="ui-checkbox" name="${name}" value="${esc(c.value)}"${c.checked ? " checked" : ""}> ${esc(c.label)}</label>`).join("")}</div>`;
  const copy = (text, what, id = "") =>
    `<div class="ui-copy"><code${id ? ` id="${id}"` : ""}>${esc(text)}</code><button type="button" class="ui-button ui-button-outline ui-button-sm" data-copy="${esc(text)}"><span>Copy</span><span class="sr-only"> ${what}</span></button></div>`;
  function notice(level, words, why, buttons = "") {
    const { box, text } = BrineUI.alert(document, level, "alert", why);
    text.textContent = words;
    if (buttons)
      box
        .querySelector(".ui-alert-text")
        .insertAdjacentHTML(
          "afterend",
          `<div class="ui-alert-actions">${buttons}</div>`,
        );
    return box.outerHTML;
  }
  const words = {
    exhausted: "not delivered",
    success: "succeeded",
    failure: "failed",
  };
  // A good end is its mark alone; every other state says its word.
  const badge = (state) => {
    const kind = ["delivered", "completed", "success"].includes(state)
      ? "ok"
      : ["pending", "sending", "running", "accepted"].includes(state)
        ? "running"
        : state === "expired"
          ? "waiting"
        : ["exhausted", "failure", "rejected", "stack deleted"].includes(state)
          ? "wrong"
          : ["paused", "disabled", "cancelled"].includes(state)
            ? "off"
            : "unknown";
    const word = esc(words[state] || state || "unknown");
    if (kind === "ok")
      return `<span class="ui-mark ui-mark-ok" role="img" aria-label="${word}" data-tip="${word}"></span>`;
    return `<span class="ui-state"><span class="ui-mark ui-mark-${kind}" aria-hidden="true"></span><span class="ui-word ui-word-${kind}">${word}</span></span>`;
  };
  function stamp(value) {
    const date = new Date(value);
    if (!Number.isFinite(date.getTime())) return "time unknown";
    const exact = esc(date.toLocaleString());
    return `<span class="relative-time"><time data-relative datetime="${esc(value)}">${exact}</time><span class="exact-time" hidden>${exact}</span></span>`;
  }
  function draw(html) {
    view.innerHTML = html;
    window.brineFormatTimes?.(view);
  }
  async function api(path = "/", method = "GET", body) {
    const controller = new AbortController(),
      timeout = setTimeout(() => controller.abort(), 15000);
    try {
      const headers = { Accept: "application/json" };
      if (method !== "GET") {
        headers["Content-Type"] = "application/json";
        headers["X-CSRF-Token"] = $("meta[name=csrf-token]")?.content || "";
      }
      const response = await fetch(base + path, {
        method,
        headers,
        credentials: "same-origin",
        signal: controller.signal,
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });
      let result = {};
      if (response.status !== 204) {
        try {
          result = await response.json();
        } catch {
          throw new Error(
            "Configuration could not be read. Sign in again or refresh.",
          );
        }
      }
      if (!response.ok)
        throw new Error(result.error || "Webhook request unavailable");
      return result;
    } catch (e) {
      if (e.name === "AbortError")
        throw new Error(
          "Request timed out. Its outcome may be unknown. Refresh before trying again.",
        );
      throw e;
    } finally {
      clearTimeout(timeout);
    }
  }
  function show(title, body) {
    dialogGeneration++;
    $("#hooks-dialog-title").textContent = title;
    $("#hooks-dialog-body").innerHTML = body;
    if (!dialog.open) dialog.showModal();
    schedule();
  }
  function hide() {
    dialogGeneration++;
    $("#hooks-dialog-body").replaceChildren();
    dialog.close();
  }
  dialog.addEventListener("cancel", () => {
    dialogGeneration++;
    $("#hooks-dialog-body").replaceChildren();
  });
  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    if ($("#hooks-dialog-body").hasChildNodes()) dialogGeneration++;
    $("#hooks-dialog-body").replaceChildren();
    schedule();
  });
  function secret(key, trigger, identity = "", push = false) {
    show(
      push ? "Add this webhook to your forge" : "Save this signing secret",
      `<p>For <strong>${esc(identity)}</strong>. It is shown only here and only now.</p>${copy(key, "the secret", "hooks-secret")}${trigger ? `<p>The address to send to:</p>${copy(hookURL(trigger), "the address")}` : ""}<p class="ui-dialog-text">${push ? esc(forgeHelp) : `${trigger ? 'Post <code>{"id":"your-unique-request-id"}</code> as JSON, signed with this secret. ' : ""}The key is this text as it stands, not decoded from hex.`}</p><div class="ui-dialog-actions">${action("Done", "close", "", "primary")}</div>`,
    );
  }
  function savedSecret(key, trigger, destination, identity, push = false) {
    if (destination) {
      history.replaceState(null, "", "#" + destination);
      viewGeneration++;
      render();
    }
    secret(key, trigger, identity, push);
  }
  async function unresolvedPage(cursor = "") {
    const generation = ++unresolvedGeneration,
      nav = viewGeneration;
    recoveryManage = false;
    unresolvedRows = [];
    view.setAttribute("aria-busy", "true");
    document.querySelectorAll("#hooks-tabs a").forEach((a) => {
      if (a.hash === "#incoming") a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    });
    draw(heading("Unresolved requests") + '<p role="status">Reading</p>');
    try {
      const result = await api(
        "/requests?unresolved=1&cursor=" + encodeURIComponent(cursor),
      );
      if (
        generation !== unresolvedGeneration ||
        nav !== viewGeneration ||
        !route().startsWith("unresolved")
      )
        return;
      unresolvedRows = result.requests;
      recoveryManage = result.can_manage === true;
      draw(
        '<a href="#incoming">← Incoming</a>' +
          heading("Unresolved requests") +
          (unresolvedRows.length
            ? requestTable(unresolvedRows, true)
            : empty("No unresolved requests")) +
          (result.next_cursor
            ? `<a class="ui-button ui-button-outline" href="#unresolved/${encodeURIComponent(result.next_cursor)}">Next</a>`
            : ""),
      );
    } catch (e) {
      if (generation === unresolvedGeneration && nav === viewGeneration)
        draw(notice("unknown", "Unresolved requests not readable", e.message));
    } finally {
      if (generation === unresolvedGeneration && nav === viewGeneration)
        view.setAttribute("aria-busy", "false");
    }
  }
  async function load(force = false) {
    if (pending && !force) return;
    if (route().startsWith("unresolved"))
      return unresolvedPage(route().split("/")[1] || "");
    const generation = ++loadGeneration;
    view.setAttribute("aria-busy", "true");
    try {
      const result = await api();
      if (generation !== loadGeneration) return;
      data = result;
      available = true;
      status.textContent = "";
      drawHealth();
      render();
    } catch (e) {
      if (generation !== loadGeneration) return;
      available = false;
      status.textContent = "";
      health.replaceChildren();
      draw(
        notice(
          "unknown",
          "Webhooks not readable",
          e.message,
          action("Try again", "refresh", "", "outline") +
            '<a class="ui-button ui-button-ghost ui-button-sm" href="#unresolved">Unresolved requests</a>',
        ),
      );
    } finally {
      if (generation === loadGeneration)
        view.setAttribute("aria-busy", "false");
      schedule();
    }
  }
  function schedule() {
    clearTimeout(timer);
    const prefs = BrineUI.live.read();
    if (
      !paused &&
      prefs.enabled &&
      document.visibilityState === "visible" &&
      !dialog.open &&
      !pending &&
      !["endpoint", "trigger", "unresolved"].includes(route().split("/")[0]) &&
      !view.contains(document.activeElement)
    )
      timer = setTimeout(load, prefs.interval * 1000);
  }
  function drawHealth() {
    const parts = {
      delivery: "Deliveries",
      incoming: "Incoming requests",
      observations: "Container events",
    };
    health.innerHTML = Object.entries(parts)
      .filter(
        ([part]) => !["running", "disabled"].includes(data.health?.[part]),
      )
      .map(([part, name]) => {
        const state = data.health?.[part];
        return state === "stopped" || state === "failing"
          ? notice(
              "wrong",
              `${name} ${state === "stopped" ? "stopped" : "failing"}`,
              "Brine's log says why.",
            )
          : notice(
              "unknown",
              `${name} unknown`,
              "Brine could not read whether this part works.",
            );
      })
      .join("");
  }
  function heading(title, buttons = "") {
    return `<div class="hooks-heading"><h2 class="ui-section-title">${title}</h2>${buttons}</div>`;
  }
  function empty(title) {
    return `<section class="ui-empty"><h2 class="ui-empty-title">${title}</h2></section>`;
  }
  function render() {
    if (!available || !data) return;
    const r = route(),
      section = r.startsWith("endpoint")
        ? "outgoing"
        : r.startsWith("trigger") || r.startsWith("unresolved")
          ? "incoming"
          : r;
    document.querySelectorAll("#hooks-tabs a").forEach((a) => {
      if (a.hash === "#" + section) a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    });
    if (r.startsWith("unresolved"))
      return unresolvedPage(r.split("/")[1] || "");
    if (r.startsWith("endpoint")) return endpointForm(r.split("/")[1]);
    if (r.startsWith("trigger")) return triggerForm(r.split("/")[1]);
    const manage = data.can_manage;
    if (section === "deliveries") {
      draw(
        data.deliveries.length
          ? deliveryTable(data.deliveries)
          : empty("No deliveries"),
      );
      for (const d of data.deliveries) if (opened.has(d.id)) readAttempts(d);
      return;
    }
    if (section === "incoming") {
      draw(
        heading(
          "Triggers",
          manage ? action("Add trigger", "new-trigger", "", "primary") : "",
        ) +
          data.triggers.map((t) => triggerItem(t, manage)).join("") +
          heading(
            "Requests",
            '<a class="ui-button ui-button-outline ui-button-sm" href="#unresolved">Unresolved requests</a>',
          ) +
          damagedNote(data.damaged_requests) +
          (data.requests.length ? requestTable(data.requests) : ""),
      );
      return;
    }
    draw(
      heading(
        "Endpoints",
        manage ? action("Add endpoint", "new-endpoint", "", "primary") : "",
      ) + data.endpoints.map((ep) => endpointItem(ep, manage)).join(""),
    );
  }
  const item = (name, line, buttons, more) =>
    `<article class="set-item" aria-label="${esc(name)}"><h3><bdi>${esc(name)}</bdi></h3><p>${line}</p>${buttons ? `<div class="set-item-acts">${buttons}</div>` : ""}${more}</article>`;
  function endpointItem(ep, manage) {
    const last = data.deliveries.find((d) => d.endpoint_id === ep.id),
      id = `hooks-events-${esc(ep.id)}`;
    return item(
      ep.name,
      `<bdi>${esc(ep.url)}</bdi>`,
      manage
        ? (data.on ? action("Test", "test", ep.id, "outline", `to ${ep.name}`) : "") +
            action("Edit", "edit-endpoint", ep.id, "ghost", ep.name) +
            action(
              ep.enabled ? "Pause" : "Enable",
              "toggle-endpoint",
              ep.id,
              "ghost",
              ep.name,
            ) +
            action(
              "Rotate secret",
              "rotate-endpoint",
              ep.id,
              "ghost",
              `of ${ep.name}`,
            ) +
            action("Remove", "delete-endpoint", ep.id, "ghost", ep.name)
        : "",
      `<div class="hooks-facts">${ep.enabled ? "" : badge("paused")}${opens(id, `<span>${ep.events.length} event${ep.events.length === 1 ? "" : "s"}</span>`)}${ep.stacks.length ? `<span>Only ${ep.stacks.map(stackLabel).map(esc).join(", ")}</span>` : ""}${last ? `<span>${badge(last.status)} ${stamp(last.updated_at)}${last.status !== "delivered" && last.http_status ? ` · HTTP ${last.http_status}` : ""}</span>` : ""}</div><ul id="${id}" hidden>${ep.events.map((e) => `<li>${esc(eventName(e))} <code>${esc(e)}</code></li>`).join("")}</ul>`,
    );
  }
  function triggerItem(t, manage) {
    const gone = stackGone(t),
      state = gone
        ? "stack deleted"
        : expired(t)
          ? "expired"
          : t.enabled
            ? ""
            : "disabled",
      stack = data.stack_names?.[t.stack_id], // its "host/name"
      id = `hooks-address-${esc(t.id)}`,
      // A stack's backups and its own updates are changed on its page.
      own = {
        backup: ["Backups", "?tab=backups"],
        "auto-update": ["Stack", ""],
      }[t.action];
    const when = !t.schedule
      ? ""
      : t.until
        ? `${t.steps.join(", ")} · ${t.days.join(", ")} ${t.schedule.at}–${t.until} · ${t.schedule.zone}`
        : `${t.schedule.day ? `Weekly ${weekdays[t.schedule.day]}` : "Daily"} ${t.schedule.at} · ${t.schedule.zone}`;
    const change = gone
      ? ""
      : own
        ? stack
          ? `<a class="ui-button ui-button-ghost ui-button-sm" href="/stacks/${esc(stack)}${own[1]}">${own[0]}</a>`
          : ""
        : action("Edit", "edit-trigger", t.id, "ghost", t.name) +
          (expired(t)
            ? ""
            : action(
                t.enabled ? "Pause" : "Enable",
                "toggle-trigger",
                t.id,
                "ghost",
                t.name,
              )) +
          (t.schedule
            ? ""
            : action(
                "Rotate secret",
                "rotate-trigger",
                t.id,
                "ghost",
                `of ${t.name}`,
              ));
    return item(
      t.name,
      `${esc(actionName(t.action))} · ${esc(bindingLabel(t))}`,
      manage
        ? change + action("Remove", "delete-trigger", t.id, "ghost", t.name)
        : "",
      `<div class="hooks-facts">${state ? badge(state) : ""}${when ? `<span>${esc(when)}</span>` : gone ? "" : opens(id, "<span>Address</span>")}${t.no_end_date ? "" : `<span>Ends ${esc(new Date(t.expires_at).toLocaleDateString())}</span>`}</div>${when || gone ? "" : `<div id="${id}" hidden>${copy(hookURL(t.id), "the address")}</div>`}`,
    );
  }
  function expired(t) {
    return data.expired_triggers.includes(t.id);
  }
  function damagedNote(n) {
    return n
      ? notice(
          "wrong",
          `${n} request${n === 1 ? "" : "s"} not readable`,
          `${n === 1 ? "Its record was set aside. It" : "Their records were set aside. They"} will not run.`,
        )
      : "";
  }
  function stackGone(t) {
    return !!data.deleted_stack_triggers?.includes(t.id);
  }
  function bindingLabel(t) {
    if (stackGone(t)) return "the stack no longer exists";
    const found = data.options.find(
      (o) => o.stack_id === t.stack_id && o.target_id === t.target_id,
    );
    return found
      ? `${found.stack_name} on ${found.target_name}`
      : `${shortName(t.stack_id) || t.stack_id} on ${t.target_id} (not reached)`;
  }
  const shortName = (id) => data.stack_names?.[id]?.split("/").pop();
  function stackLabel(id) {
    return (
      data.options.find((o) => o.stack_id === id)?.stack_name ||
      shortName(id) ||
      id
    );
  }
  const facts = (pairs) =>
    `<dl class="ui-lines-facts">${pairs.map(([name, value]) => `<div><dt>${name}</dt><dd>${value}</dd></div>`).join("")}</dl>`;
  // Why a delivery is not delivered. One that waits for another attempt says so
  // in words; its code is with its attempts.
  function deliveryWhy(d) {
    const code = d.http_status ? "HTTP " + d.http_status : d.error_category || "";
    const unreached = d.error_category === "network_unavailable";
    if (d.status !== "pending" || !(unreached || d.http_status)) return code;
    return `${unreached ? "Address not reached" : code}; will try again`;
  }
  function deliveryTable(rows) {
    return `<table class="ui-table ui-table-cards" aria-label="Deliveries, newest first"><thead><tr><th scope="col">Event</th><th scope="col">To</th><th scope="col">Outcome</th><th scope="col">Delivery</th><th scope="col">Time</th></tr></thead><tbody>${rows
      .map((d) => {
        const id = `hooks-delivery-${esc(d.id)}`;
        return `<tr class="ui-row"><td class="ui-cell-name">${opens(id, `<span>${esc(eventName(d.event.type))}</span>`, `data-hook="delivery" data-id="${esc(d.id)}"`)}<div class="ui-cell-sub">${esc(d.event.stack.name || d.event.stack.id || "")}</div></td><td data-l="To" class="ui-cell-muted">${esc(data.endpoints.find((e) => e.id === d.endpoint_id)?.name || "removed endpoint")}</td><td ${d.event.outcome ? 'data-l="Outcome"' : ""}>${d.event.outcome ? badge(d.event.outcome) : ""}</td><td data-l="Delivery">${badge(d.status)}${d.status === "delivered" ? "" : `<div class="ui-cell-sub">${esc(deliveryWhy(d))}</div>`}</td><td class="ui-cell-muted">${stamp(d.updated_at)}</td></tr><tr id="${id}" hidden><td colspan="5">${deliveryDetail(d)}</td></tr>`;
      })
      .join("")}</tbody></table>`;
  }
  const attemptsKey = (d) => `${d.id} ${d.updated_at}`;
  function deliveryDetail(d) {
    const read = attempts.get(attemptsKey(d)),
      source = d.event.source.kind,
      target = d.event.target.name || d.event.target.id;
    return (
      facts([
        ["Type", `<code>${esc(d.event.type)}</code>`],
        ...(d.event.action ? [["Action", esc(d.event.action)]] : []),
        ["Reported outcome", esc(d.event.outcome || "not reported")],
        ...(source ? [["Source", esc(source)]] : []),
        ...(target ? [["Target", esc(target)]] : []),
      ]) +
      (!read
        ? '<p role="status">Reading attempts</p>'
        : read.error
          ? notice("unknown", "Attempts not readable", read.error)
          : `<ul>${read.map((a) => `<li>Attempt ${a.number} · ${a.http_status ? "HTTP " + a.http_status : esc(a.error_category)} · ${esc(new Date(a.at).toLocaleString())} · ${a.duration_ms} ms</li>`).join("") || "<li>No attempts yet</li>"}</ul>`) +
      opens(`hooks-payload-${esc(d.id)}`, "<span>What was sent</span>") +
      `<pre id="hooks-payload-${esc(d.id)}" hidden>${esc(JSON.stringify(d.event, null, 2))}</pre>` +
      (data.can_manage && data.on
        ? `<div>${action("Send again", "redeliver", d.id, "outline")}</div>`
        : "")
    );
  }
  async function readAttempts(d) {
    const key = attemptsKey(d);
    if (attempts.has(key)) return;
    let read;
    try {
      read = (
        await api("/deliveries/" + encodeURIComponent(d.id) + "/attempts")
      ).attempts;
      attempts.set(key, read);
    } catch (e) {
      read = { error: e.message };
    }
    const cell = document.getElementById(
      `hooks-delivery-${d.id}`,
    )?.firstElementChild;
    if (!cell) return;
    if (read.error) attempts.set(key, read);
    cell.innerHTML = deliveryDetail(d);
    if (read.error) attempts.delete(key); // opened again, it is read again
  }
  function requestTable(rows, recovery = false) {
    const trigger = (r) => {
      if (!available || !data) return "trigger unknown";
      return (
        data.triggers.find((t) => t.id === r.trigger_id)?.name ||
        (r.binding?.step ? `Run ${r.binding.name}` : "removed trigger")
      );
    };
    return `<table class="ui-table ui-table-cards" aria-label="Incoming requests"><thead><tr><th scope="col">Request</th><th scope="col">Trigger</th><th scope="col">State</th><th scope="col">Time</th><th scope="col"><span class="sr-only">Action</span></th></tr></thead><tbody>${rows
      .map((r) => {
        const state =
            r.status === "completed" ? r.outcome || "unknown" : r.status,
          why =
            state === "success"
              ? ""
              : [
                  r.outcome && r.outcome !== state
                    ? `outcome ${r.outcome}`
                    : "",
                  holds[r.reason] || r.reason,
                ]
                  .filter(Boolean)
                  .join(" · ");
        return `<tr class="ui-row"><td class="ui-cell-name">${esc(r.idempotency_key)}<div class="ui-cell-sub">${esc(r.operation_id || r.id)}</div></td><td data-l="Trigger" class="ui-cell-muted">${esc(trigger(r))}</td><td class="ui-cell-state">${badge(state)}${why ? `<div class="ui-cell-sub">${esc(why)}</div>` : ""}</td><td class="ui-cell-muted">${stamp(r.updated_at)}</td><td class="ui-cell-act">${(recovery ? recoveryManage : data?.can_manage) && r.status === "unknown" ? action("Release", "resolve", r.id, "outline", r.idempotency_key) : ""}</td></tr>`;
      })
      .join("")}</tbody></table>`;
  }
  const pendingMessage =
    "Another change is still being saved. What you typed stays here; save it in a moment.";
  function syncPendingForm() {
    const button = view.querySelector("#hooks-form button[type=submit]"),
      error = $("#hooks-form-error");
    if (!button) return;
    if (pending && !button.disabled) {
      button.dataset.pendingWait = "true";
      button.disabled = true;
      if (error) BrineUI.tell(error, pendingMessage);
    } else if (!pending && button.dataset.pendingWait) {
      button.disabled = false;
      delete button.dataset.pendingWait;
      if (error?.textContent === pendingMessage) error.textContent = "";
    }
  }
  function endpointForm(id) {
    const ep = data.endpoints.find((e) => e.id === id);
    if (id && !ep)
      return draw(
        notice(
          "unknown",
          "Endpoint not found",
          "It was removed or changed elsewhere. Refresh to read it again.",
        ),
      );
    const stacks = [
      ...new Map(data.options.map((o) => [o.stack_id, o])).values(),
    ];
    for (const sid of ep?.stacks || [])
      if (!stacks.some((s) => s.stack_id === sid))
        stacks.push({ stack_id: sid, stack_name: sid });
    draw(
      heading(ep ? "Edit endpoint" : "Add endpoint") +
        `<form id="hooks-form" data-kind="endpoint" data-id="${esc(id || "")}">` +
        input("Name", "name", ep?.name, 'required maxlength="100"') +
        input(
          "Address",
          "url",
          ep?.url,
          'required type="url" pattern="https://.*" placeholder="https://"',
          "HTTPS only, with no login or query in it. One on a private network needs <code>--webhooks-allow-private-cidr</code>. Another address gets another secret.",
        ) +
        row(
          "Stacks",
          "hooks-scope",
          `<select class="ui-select" id="hooks-scope" name="scope"><option value="all">All, later ones too</option><option value="selected"${ep?.stacks.length ? " selected" : ""}>Only those chosen</option></select><div id="hooks-stack-selection"${ep?.stacks.length ? "" : " hidden"}>${
            checks(
              "Chosen stacks",
              "hooks-stacks",
              "stack",
              stacks.map((s) => ({
                value: s.stack_id,
                label: s.stack_name,
                checked: ep?.stacks.includes(s.stack_id),
              })),
            ) || ""
          }${stacks.length ? "" : "No stacks can be chosen"}</div>`,
        ) +
        row(
          "Tell it when",
          "hooks-events",
          checks(
            "Tell it when",
            "hooks-events",
            "event",
            data.catalog.map((e) => ({
              value: e,
              label: eventName(e),
              checked: ep?.events.includes(e),
            })),
          ),
          "An event can arrive twice: drop one whose ID you have seen. Events never hold files, values, secrets or logs.",
          true,
        ) +
        row(
          "On",
          "hooks-enabled",
          `<input type="checkbox" class="ui-switch" id="hooks-enabled" name="enabled"${!ep || ep.enabled ? " checked" : ""}>`,
        ) +
        formEnd("outgoing") +
        "</form>",
    );
    view.querySelector("[name=scope]").onchange = (e) =>
      ($("#hooks-stack-selection").hidden = e.target.value !== "selected");
    $("#hooks-form").onsubmit = submitForm;
    syncPendingForm();
  }
  const formEnd = (back, off = false) =>
    `<div class="ui-save"><button class="ui-button ui-button-primary" type="submit"${off ? " disabled" : ""}>Save</button><a href="#${back}" class="ui-button ui-button-ghost">Cancel</a><div class="ui-save-answer" id="hooks-form-error" role="alert"></div></div>`;
  // What a trigger is given, for the dialog that asks before it is saved.
  function permission(opt, chosen) {
    if (chosen === "git-push")
      return `A push to this stack's repository and branch runs its Git auto-deploy on ${opt.target_name}.`;
    return `It may ask for ${actionName(chosen)} of ${opt.stack_name} on ${opt.target_name}, and nothing else. The stack's review rules still apply.`;
  }
  function triggerForm(id) {
    const t = data.triggers.find((t) => t.id === id);
    if (id && !t)
      return draw(
        notice(
          "unknown",
          "Trigger not found",
          "It was removed or changed elsewhere. Refresh to read it again.",
        ),
      );
    const missingBinding =
      t &&
      !data.options.some(
        (o) => o.stack_id === t.stack_id && o.target_id === t.target_id,
      );
    const options =
      (missingBinding
        ? '<option value="" disabled selected>The saved stack is not available: choose another</option>'
        : "") +
      data.options
        .map(
          (o, i) =>
            `<option value="${i}" ${o.stack_id === t?.stack_id && o.target_id === t?.target_id ? "selected" : ""}>${esc(o.stack_name)} on ${esc(o.target_name)}</option>`,
        )
        .join("");
    draw(
      heading(t ? "Edit trigger" : "Add trigger") +
        (data.options_partial
          ? notice(
              "unknown",
              "Some stacks are missing",
              "A host could not be asked, so what it offers is not listed. Refresh to ask again.",
            )
          : "") +
        `<form id="hooks-form" data-kind="trigger" data-id="${esc(id || "")}">` +
        input("Name", "name", t?.name, 'required maxlength="100"') +
        row(
          "Stack",
          "hooks-binding",
          `<select class="ui-select" required name="binding" id="hooks-binding"${options ? "" : " disabled"}>${options || `<option>${data.options_available ? "No stack can be chosen" : "Stacks not readable"}</option>`}</select>`,
        ) +
        row(
          "Action",
          "hooks-action",
          '<select class="ui-select" required name="action" id="hooks-action" aria-describedby="hooks-action-help"></select>',
          "Update pulls newer images, saves data as a review would, then deploys, with the stack’s rollback setting. Deploy does not fetch newer images, unless the recipe’s pull policy is always.",
        ) +
        (!t || t.schedule
          ? `<div id="hooks-daily">${input("Daily at", "schedule_at", t?.schedule?.at || "", 'type="time"' + (t ? " required" : ""), "Empty: it takes signed requests instead. A time missed while Brine is down runs up to an hour late, or not at all.")}${input("Time zone", "schedule_zone", t?.schedule?.zone || Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC", 'maxlength="100"', "A name such as Europe/London.")}</div>`
          : "") +
        input(
          "Requests a minute",
          "limit",
          t?.requests_per_minute || 5,
          'type="number" min="1" max="60" required',
        ) +
        input(
          "Ends",
          "expiry",
          t?.expires_at
            ? new Date(t.expires_at).toISOString().slice(0, 16)
            : "",
          'type="datetime-local"',
          "In UTC. Empty: it does not end.",
        ) +
        row(
          "On",
          "hooks-enabled",
          `<input type="checkbox" class="ui-switch" id="hooks-enabled" name="enabled"${!t || t.enabled ? " checked" : ""}>`,
        ) +
        formEnd("incoming", !options) +
        "</form>",
    );
    const update = () => {
      const selected = $("#hooks-action").value || t?.action;
      const binding = $("#hooks-binding").value,
        opt = binding === "" ? null : data.options[Number(binding)];
      const missingAction = t && !opt?.actions.includes(selected);
      $("#hooks-action").innerHTML =
        (missingAction
          ? '<option value="" disabled selected>The saved action is not available: choose another</option>'
          : "") +
        (opt?.actions || [])
          .filter((a) => !(t?.schedule && a === "git-push"))
          .map(
            (a) =>
              `<option value="${esc(a)}" ${a === selected ? "selected" : ""}>${esc(actionName(a))}</option>`,
          )
          .join("");
      // A push comes from the forge, never by the clock.
      const push = $("#hooks-action").value === "git-push",
        time = $("#hooks-schedule_at");
      if (time) {
        $("#hooks-daily").hidden = push;
        if (push) time.value = "";
      }
    };
    $("#hooks-binding").onchange = update;
    $("#hooks-action").onchange = update;
    update();
    $("#hooks-form").onsubmit = submitForm;
    syncPendingForm();
  }
  const lateSecret =
    "Saved. The new secret was not shown, because you had moved on. Rotate it to get another.";
  async function mutate(path, method, body, onSuccess) {
    if (pending) return;
    const nav = viewGeneration,
      modal = dialogGeneration,
      buttons = [
        ...view.querySelectorAll(
          "#hooks-form input:not(:disabled),#hooks-form select:not(:disabled),#hooks-form textarea:not(:disabled),#hooks-form button:not(:disabled)",
        ),
      ];
    pending = true;
    loadGeneration++;
    clearTimeout(timer);
    buttons.forEach((b) => (b.disabled = true));
    status.textContent = "Saving";
    try {
      const result = await api(path, method, body);
      if (nav !== viewGeneration || modal !== dialogGeneration || paused) {
        status.textContent = lateSecret;
        return;
      }
      await load(true);
      status.textContent = "Saved.";
      if (
        onSuccess &&
        nav === viewGeneration &&
        modal === dialogGeneration &&
        !paused
      )
        onSuccess(result);
      else if (onSuccess) status.textContent = lateSecret;
    } catch (e) {
      status.textContent = e.message;
      if (nav === viewGeneration) {
        const box = $("#hooks-form-error");
        if (box) BrineUI.tell(box, e.message);
      }
    } finally {
      pending = false;
      buttons.forEach((b) => (b.disabled = false));
      syncPendingForm();
      schedule();
    }
  }
  function confirm(title, message, run, inspection = false, tone = "primary") {
    show(
      title,
      `<p class="ui-dialog-text">${esc(message)}</p>${inspection ? '<p class="ui-dialog-text">Look at the target first: nothing of this request may still run there. Releasing only lets the stack take requests again. It restores, repeats and approves nothing, and the reported outcome stays as it is.</p><label class="ui-label ui-dialog-check"><input type="checkbox" class="ui-checkbox" id="hooks-inspected"> I looked at the target, and it is safe to release</label>' : ""}<div class="ui-dialog-actions">${action("Cancel", "close")}<button type="button" id="hooks-confirm" class="ui-button ui-button-${tone}" ${inspection ? "disabled" : ""}>${esc(title)}</button></div>`,
    );
    if (inspection)
      $("#hooks-inspected").onchange = (e) =>
        ($("#hooks-confirm").disabled = !e.target.checked);
    $("#hooks-confirm").onclick = () => {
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
    if (form.dataset.kind === "endpoint") {
      const old = data.endpoints.find((e) => e.id === id);
      const events = d.getAll("event"),
        stacks = d.get("scope") === "all" ? [] : d.getAll("stack");
      if (!events.length || (d.get("scope") === "selected" && !stacks.length)) {
        BrineUI.tell(
          $("#hooks-form-error"),
          "Choose at least one event, and a stack where only chosen ones count.",
        );
        return;
      }
      const value = {
        ...(old || {}),
        name: d.get("name"),
        url: d.get("url"),
        events,
        stacks,
        enabled: d.has("enabled"),
      };
      const save = () =>
        mutate(
          "/endpoints" + (id ? "/" + encodeURIComponent(id) : ""),
          id ? "PUT" : "POST",
          value,
          (result) => {
            if (result.secret)
              savedSecret(result.secret, null, "outgoing", value.name);
            else location.hash = "outgoing";
          },
        );
      if (old && old.url !== value.url)
        confirm(
          "Change address",
          "Deliveries that wait are cancelled, and a new secret is made. One that is on its way may still reach the old address.",
          save,
        );
      else save();
    } else {
      const opt = !d.get("binding")
        ? null
        : data.options[Number(d.get("binding"))];
      if (!opt || !opt.actions.includes(d.get("action"))) return;
      const old = data.triggers.find((t) => t.id === id);
      const expiry = d.get("expiry") ? new Date(d.get("expiry") + "Z") : null;
      if (expiry && !Number.isFinite(expiry.getTime())) return;
      const value = {
        ...(old || {}),
        name: d.get("name"),
        stack_id: opt.stack_id,
        target_id: opt.target_id,
        action: d.get("action"),
        schedule: d.get("schedule_at")
          ? { at: d.get("schedule_at"), zone: d.get("schedule_zone") }
          : undefined,
        requests_per_minute: Number(d.get("limit")),
        no_end_date: !expiry,
        expires_at: expiry?.toISOString(),
        enabled: d.has("enabled"),
      };
      confirm(
        "Save trigger",
        permission(opt, value.action) +
          (value.schedule
            ? ` It runs daily at ${value.schedule.at} (${value.schedule.zone}).`
            : "") +
          (old
            ? " Requests that wait are cancelled." +
              (value.schedule ||
              (old.stack_id === value.stack_id &&
                old.target_id === value.target_id)
                ? ""
                : " A new secret is made.")
            : ""),
        () =>
          mutate(
            "/triggers" + (id ? "/" + encodeURIComponent(id) : ""),
            id ? "PUT" : "POST",
            value,
            (result) => {
              if (result.secret)
                savedSecret(
                  result.secret,
                  result.trigger.id,
                  "incoming",
                  value.name,
                  value.action === "git-push",
                );
              else location.hash = "incoming";
            },
          ),
      );
    }
  }
  document.addEventListener("click", (e) => {
    const b = e.target.closest("[data-hook]");
    if (!b) return;
    const id = b.dataset.id,
      a = b.dataset.hook;
    const ep = data?.endpoints.find((x) => x.id === id),
      t = data?.triggers.find((x) => x.id === id);
    if (a === "close") hide();
    if (a === "refresh") load();
    if (a === "new-endpoint") location.hash = "endpoint";
    if (a === "edit-endpoint") location.hash = "endpoint/" + id;
    if (a === "new-trigger") location.hash = "trigger";
    if (a === "edit-trigger") location.hash = "trigger/" + id;
    if (a === "delivery") {
      const d = data.deliveries.find((d) => d.id === id);
      opened.add(id);
      if (d) readAttempts(d);
    }
    if (a === "test")
      confirm(
        "Test",
        `Sends a real event to ${ep?.name}. No stack is touched.`,
        () =>
          mutate("/endpoints/" + id + "/test", "POST", {}, () => {
            location.hash = "deliveries";
            status.textContent =
              "The test is queued. Its line here says whether it arrives.";
          }),
      );
    if (a === "redeliver")
      confirm(
        "Send again",
        "The receiver may already have it. It gets the same event ID once more; no operation runs again.",
        () => mutate("/deliveries/" + id + "/redeliver", "POST", {}),
      );
    if (a === "toggle-endpoint" && ep)
      mutate("/endpoints/" + id, "PUT", { ...ep, enabled: !ep.enabled });
    if (a === "toggle-trigger" && t)
      confirm(
        t.enabled ? "Pause trigger" : "Enable trigger",
        t.enabled
          ? "Requests that wait are cancelled. An action that has started may finish."
          : `It may ask for ${actionName(t.action)} again.`,
        () => mutate("/triggers/" + id, "PUT", { ...t, enabled: !t.enabled }),
      );
    if (a === "rotate-endpoint" && ep)
      confirm(
        "Rotate secret",
        "Deliveries that wait are cancelled. Give the receiver the new secret. One that is on its way may finish.",
        () =>
          mutate(
            "/endpoints/" + id + "/rotate",
            "POST",
            { version: ep.version },
            (r) => secret(r.secret, null, ep.name),
          ),
        false,
        "danger",
      );
    if (a === "rotate-trigger" && t)
      confirm(
        "Rotate secret",
        "The old secret stops at once, and requests that wait are cancelled. An action that has started may finish.",
        () =>
          mutate(
            "/triggers/" + id + "/rotate",
            "POST",
            { version: t.version },
            (r) => secret(r.secret, id, t.name, t.action === "git-push"),
          ),
        false,
        "danger",
      );
    if (a === "delete-endpoint" && ep)
      confirm(
        "Remove endpoint",
        `Nothing more is sent to ${ep.name}, and deliveries that wait are cancelled.`,
        () => mutate("/endpoints/" + id, "DELETE", { version: ep.version }),
        false,
        "danger",
      );
    if (a === "delete-trigger" && t)
      confirm(
        "Remove trigger",
        `${t.name} can ask for nothing more, and requests that wait are cancelled. What has started, or may have, is not undone.`,
        () => mutate("/triggers/" + id, "DELETE", { version: t.version }),
        false,
        "danger",
      );
    if (a === "resolve") {
      const r = (
        route().startsWith("unresolved") ? unresolvedRows : data.requests
      ).find((r) => r.id === id);
      if (r)
        confirm(
          "Release the stack",
          `Request ${r.id} (${r.idempotency_key}): ${r.binding?.action || "action not known"} of stack ${r.binding?.stack_id || "not known"} on target ${r.binding?.target_id || "not known"}, operation ${r.operation_id || "not reported"}. Its state is ${r.status}, the reported outcome ${r.outcome || "not known"}.`,
          () =>
            mutate("/requests/" + id + "/resolve", "POST", {
              expected_updated: r.updated_at,
              inspected: true,
            }),
          true,
        );
    }
  });
  $("#hooks-refresh").onclick = () => load();
  window.addEventListener("hashchange", () => {
    viewGeneration++;
    unresolvedGeneration++;
    loadGeneration++;
    view.setAttribute("aria-busy", "false");
    if (dialog.open) hide();
    status.textContent = "";
    if (route().startsWith("unresolved") || !available || !data) load(true);
    else render();
    schedule();
  });
  document.addEventListener("visibilitychange", schedule);
  window.addEventListener("storage", (e) => {
    if (e.key === BrineUI.live.key) schedule();
  });
  view.addEventListener("focusin", schedule);
  view.addEventListener("focusout", () => setTimeout(schedule, 0));
  window.addEventListener("pagehide", () => {
    viewGeneration++;
    unresolvedGeneration++;
    paused = true;
    clearTimeout(timer);
    if (dialog.open) hide();
    $("#hooks-dialog-body").replaceChildren();
  });
  window.addEventListener("pageshow", (e) => {
    paused = false;
    if (e.persisted && route().startsWith("unresolved")) load(true);
    schedule();
  });
  load();
})();
