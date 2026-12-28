// Commit and push of a Git stack. The dialog lists what would be committed; the push is bound to that list by its token.
(() => {
  const { stackName: name, stackRef: at } = document.querySelector('.stack-page').dataset;
  const byId = id => document.getElementById(id);
  let pushToken = '';
  let pushReviews = 0;

  document.addEventListener('click', event => {
    if (event.target.closest('[data-review-push]')) reviewPush();
    if (event.target.closest('#push-confirm')) {
      byId('push-modal').close();
      pushStack(JSON.stringify({token: pushToken, message: byId('push-message').value || 'chore: update stack via brine'}));
    }
  });

  async function reviewPush() {
    const files = byId('push-files');
    const confirm = byId('push-confirm');
    const review = ++pushReviews;
    pushToken = '';
    confirm.disabled = true;
    confirm.textContent = 'Commit and push';
    const message = byId('push-message-field');
    message.hidden = false;
    files.textContent = 'Comparing with the remote…';
    byId('push-modal').showModal();
    let text = 'The changes could not be read. Nothing was changed.';
    let token = '';
    let pushOnly = false;
    let arrived = false;
    try {
      const res = await fetch(`/api/stacks/${at}/git/push`, {headers: brineHeaders({}), cache: 'no-store'});
      const answer = res.redirected ? null : await res.json();
      if (res.ok && answer) {
        const lines = (answer.files || []).map(file => `${file.status.padEnd(8)}${file.path}`);
        const commits = answer.commits || [];
        pushOnly = !lines.length && commits.length > 0;
        arrived = !!answer.arrived;
        if (commits.length) {
          if (lines.length) lines.push('');
          lines.push('Commits not yet pushed:', ...commits);
          if (answer.more) lines.push(`and ${answer.more} more`);
        }
        if (arrived) {
          if (lines.length) lines.push('');
          lines.push('The earlier push did arrive: the remote has those commits. Done.');
        }
        if (answer.secrets) {
          lines.push('', ...answer.secrets.map(name => `Refused ${name}: the name says it holds keys or passwords.`));
          lines.push('Nothing is committed or pushed while it is listed.');
        } else if ((answer.files || []).length || commits.length) {
          token = answer.token;
        }
        text = lines.join('\n') || 'There is nothing to commit or push.';
      } else if (answer && answer.error) {
        text = answer.error;
      }
    } catch {
      // The fixed text above stands.
    }
    if (review !== pushReviews) return;
    files.textContent = text;
    pushToken = token;
    confirm.disabled = !token;
    if (pushOnly) {
      message.hidden = true;
      confirm.textContent = 'Push';
    }
    if (arrived) htmx.trigger(document.body, 'git-refresh');
  }

  function setActionStatus(status, text, kind) {
    status.firstElementChild.className = 'ui-mark ui-mark-' + kind;
    status.lastElementChild.className = 'ui-word ui-word-' + kind;
    status.lastElementChild.textContent = text;
  }

  // A Git push streams its output. A stream that ends with neither a done nor an
  // error marker is unknown, never success, and is never replayed.
  async function pushStack(body) {
    const output = byId('action-output');
    const log = byId('action-log');
    const title = byId('action-title');
    const status = byId('action-status');
    const started = Date.now();
    const release = holdStackActions();
    if (!release) return;
    let operationStream;

    function showUnknownAction() {
      const message = 'Git push outcome unknown';
      const guidance = 'Inspect the local repository and remote branch before retrying';
      log.textContent += `\n${message}. ${guidance}.\n`;
      title.textContent = message;
      setActionStatus(status, 'unknown', 'unknown');
      showToast(`${message}. ${guidance}.`, 'error');
    }

    function showCompletedAction() {
      const elapsed = ((Date.now() - started) / 1000).toFixed(1);
      title.textContent = `Git push complete in ${elapsed}s`;
      setActionStatus(status, 'complete', 'ok');
      showToast('Git push complete', 'success');
    }

    // A push can change what a plan was made from: cancel an in-flight plan and
    // clear its result so a late response cannot restore it.
    const plan = byId('host-plan-button');
    if (plan) htmx.trigger(plan, 'htmx:abort');
    document.dispatchEvent(new Event('brine:close-plan'));

    output.hidden = false;
    log.textContent = '';
    title.textContent = `Pushing ${name}...`;
    setActionStatus(status, 'running', 'waiting');
    status.hidden = false;

    try {
      const res = await fetch(`/api/stacks/${at}/git/push`, {
        method: 'POST',
        body: body,
        headers: brineHeaders({'Content-Type': 'application/json'}),
      });
      if (!res.ok) {
        const text = await res.text();
        throw new Error(text || `${res.status} ${res.statusText}`);
      }

      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      const stream = BrineUI.createStreamStatus();
      operationStream = stream;
      while (true) {
        const {done, value} = await reader.read();
        if (done) break;
        const chunk = decoder.decode(value, {stream: true});
        stream.push(chunk);
        // The end marker is for the page; its words are for the reader.
        log.textContent = (log.textContent + chunk).replace(/\[brine:done\] ?/g, '');
        log.scrollTop = log.scrollHeight;
      }

      const elapsed = ((Date.now() - started) / 1000).toFixed(1);
      stream.push(decoder.decode());
      if (!stream.status.error && !stream.status.done) {
        showUnknownAction();
      } else if (stream.status.error) {
        title.textContent = `Git push failed after ${elapsed}s`;
        setActionStatus(status, 'failed', 'wrong');
        showToast('Git push failed', 'error');
      } else {
        showCompletedAction();
      }
    } catch (err) {
      if (operationStream?.status.done && !operationStream.status.error) {
        showCompletedAction();
      } else if (!operationStream?.status.error) {
        showUnknownAction();
      } else {
        log.textContent += '\n[brine:error] ' + err.message + '\n';
        title.textContent = 'Git push failed';
        setActionStatus(status, 'failed', 'wrong');
        showToast('Git push failed', 'error');
      }
    } finally {
      htmx.trigger(document.body, 'git-refresh');
      release();
    }
  }
})();
