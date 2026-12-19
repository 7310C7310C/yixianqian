/* 一线牵管理台交互（Phase A）
   - 活动列表：搜索 + 状态 chips 客户端过滤
   - 工作台：tabs / hash 深链 / 二次确认
   - CSP: script-src 'self'，本文件不得依赖 inline script 或 inline style。
   所有增强均为渐进式：元素不存在或浏览器不支持时直接跳过，不抛错。 */
(function () {
  'use strict';

  function toArray(list) {
    return Array.prototype.slice.call(list || []);
  }

  /* ------------------------------------------------------------------------
     活动列表过滤
     ---------------------------------------------------------------------- */
  function initActivityFilters() {
    var grid = document.querySelector('[data-adm-activity-grid]');
    if (!grid) {
      return;
    }
    var cards = toArray(grid.querySelectorAll('[data-adm-activity]'));
    if (!cards.length) {
      return;
    }
    var search = document.querySelector('[data-adm-activity-search]');
    var chips = toArray(document.querySelectorAll('[data-adm-activity-filter]'));
    var status = document.querySelector('[data-adm-activity-status]');
    var empty = document.querySelector('[data-adm-activity-empty]');
    var active = 'all';

    var counts = {};
    cards.forEach(function (card) {
      var key = card.getAttribute('data-adm-status') || '';
      counts[key] = (counts[key] || 0) + 1;
    });
    toArray(document.querySelectorAll('[data-adm-count]')).forEach(function (el) {
      var key = el.getAttribute('data-adm-count');
      el.textContent = String(key === 'all' ? cards.length : (counts[key] || 0));
    });

    function term() {
      return search ? String(search.value || '').trim().toLowerCase() : '';
    }

    function apply() {
      var q = term();
      var visible = 0;
      cards.forEach(function (card) {
        var cardStatus = card.getAttribute('data-adm-status') || '';
        var haystack = String(card.getAttribute('data-adm-search') || '').toLowerCase();
        var show = (active === 'all' || cardStatus === active) && (!q || haystack.indexOf(q) !== -1);
        card.hidden = !show;
        if (show) {
          visible += 1;
        }
      });
      if (empty) {
        empty.hidden = visible !== 0;
      }
      if (status) {
        status.textContent = (active === 'all' && !q)
          ? '共 ' + cards.length + ' 个活动'
          : '显示 ' + visible + ' / ' + cards.length + ' 个活动';
      }
    }

    chips.forEach(function (chip) {
      chip.addEventListener('click', function () {
        active = chip.getAttribute('data-adm-activity-filter') || 'all';
        chips.forEach(function (other) {
          other.setAttribute('aria-pressed', other === chip ? 'true' : 'false');
        });
        apply();
      });
    });

    if (search) {
      search.addEventListener('input', apply);
      search.addEventListener('search', apply);
    }
    apply();
  }

  /* ------------------------------------------------------------------------
     工作台 tabs（报名名单 / 签到 / 广播 / 设置）
     ---------------------------------------------------------------------- */
  function initTabs() {
    var bar = document.querySelector('[data-adm-tabs]');
    if (!bar) {
      return;
    }
    var tabs = toArray(bar.querySelectorAll('[data-adm-tab]'));
    var panels = toArray(document.querySelectorAll('[data-adm-panel]'));
    if (!tabs.length || !panels.length) {
      return;
    }
    var map = {};
    tabs.forEach(function (tab) {
      map[tab.getAttribute('data-adm-tab')] = tab;
    });

    function panelFor(name) {
      for (var i = 0; i < panels.length; i += 1) {
        if (panels[i].getAttribute('data-adm-panel') === name) {
          return panels[i];
        }
      }
      return null;
    }

    function nameFromHash() {
      var hash = String(window.location.hash || '').replace(/^#/, '');
      if (hash.indexOf('member-') === 0) {
        return { name: 'roster', target: hash };
      }
      if (hash === 'roster' || hash === 'signin' || hash === 'broadcast') {
        return { name: hash, target: '' };
      }
      if (hash === 'settings' || hash === 'grouping' || hash === 'poster' || hash === 'summary') {
        return { name: 'settings', target: '' };
      }
      return { name: 'roster', target: '' };
    }

    function activate(name) {
      if (!panelFor(name)) {
        name = 'roster';
      }
      tabs.forEach(function (tab) {
        var on = tab.getAttribute('data-adm-tab') === name;
        tab.setAttribute('aria-selected', on ? 'true' : 'false');
        tab.setAttribute('tabindex', on ? '0' : '-1');
      });
      panels.forEach(function (panel) {
        panel.hidden = panel.getAttribute('data-adm-panel') !== name;
      });
    }

    function scrollToPanel(name) {
      var panel = panelFor(name);
      if (!panel) {
        return;
      }
      var offset = 118;
      var y = panel.getBoundingClientRect().top + window.pageYOffset - offset;
      if (y < 0) {
        y = 0;
      }
      window.scrollTo(0, y);
    }

    function applyHash(forceScroll) {
      var info = nameFromHash();
      activate(info.name);
      if (!window.location.hash) {
        return;
      }
      if (info.target) {
        var row = document.getElementById(info.target);
        if (row) {
          row.scrollIntoView({ block: 'center' });
          return;
        }
      }
      if (forceScroll) {
        scrollToPanel(info.name);
      }
    }

    tabs.forEach(function (tab, index) {
      tab.addEventListener('click', function (event) {
        event.preventDefault();
        var name = tab.getAttribute('data-adm-tab') || 'roster';
        if (window.history && window.history.replaceState) {
          window.history.replaceState(null, '', '#' + name);
        } else {
          window.location.hash = name;
        }
        activate(name);
        scrollToPanel(name);
        tab.focus({ preventScroll: true });
      });
      tab.addEventListener('keydown', function (event) {
        var next = null;
        if (event.key === 'ArrowRight') {
          next = tabs[(index + 1) % tabs.length];
        } else if (event.key === 'ArrowLeft') {
          next = tabs[(index - 1 + tabs.length) % tabs.length];
        } else if (event.key === 'Home') {
          next = tabs[0];
        } else if (event.key === 'End') {
          next = tabs[tabs.length - 1];
        }
        if (next) {
          event.preventDefault();
          next.click();
        }
      });
    });

    window.addEventListener('hashchange', function () {
      applyHash(true);
    });

    applyHash(true);
  }


  /* ------------------------------------------------------------------------
     签到统计（未签到 / 签到率）与签到页翻页保留 tab
     ---------------------------------------------------------------------- */
  function initSigninStats() {
    var box = document.querySelector('[data-adm-signin-stats]');
    if (!box) {
      return;
    }
    var signup = Number(box.getAttribute('data-signup')) || 0;
    var checked = Number(box.getAttribute('data-checked')) || 0;
    var unchecked = box.querySelector('[data-adm-stat="unchecked"]');
    var rate = box.querySelector('[data-adm-stat="rate"]');
    if (unchecked) {
      unchecked.textContent = String(Math.max(signup - checked, 0));
    }
    if (rate) {
      rate.textContent = signup > 0 ? Math.round(checked * 100 / signup) + '%' : '—';
    }
  }

  function initSigninPagination() {
    toArray(document.querySelectorAll('[data-adm-signin-page]')).forEach(function (link) {
      var href = link.getAttribute('href') || '';
      if (href.indexOf('#roster') !== -1) {
        link.setAttribute('href', href.replace('#roster', '#signin'));
      }
    });
  }

  /* ------------------------------------------------------------------------
     轻提示 / 提交锁 / 剪贴板兜底
     ---------------------------------------------------------------------- */
  var toastTimer = null;

  function showToast(message) {
    var el = document.querySelector('.admin-toast');
    if (!el) {
      el = document.createElement('div');
      el.className = 'admin-toast';
      el.setAttribute('role', 'status');
      el.setAttribute('aria-live', 'polite');
      document.body.appendChild(el);
    }
    el.textContent = String(message || '');
    el.classList.add('is-show');
    if (toastTimer) {
      window.clearTimeout(toastTimer);
    }
    toastTimer = window.setTimeout(function () {
      el.classList.remove('is-show');
      toastTimer = null;
    }, 2200);
  }

  function lockSubmitButton(button, busyText) {
    if (!button || button.tagName !== 'BUTTON' || button.disabled) {
      return;
    }
    if (button.getAttribute('data-adm-busy') === '1') {
      return;
    }
    var label = button.getAttribute('data-adm-label');
    if (label === null) {
      label = button.textContent;
      button.setAttribute('data-adm-label', label);
    }
    button.setAttribute('data-adm-busy', '1');
    button.setAttribute('aria-busy', 'true');
    button.disabled = true;
    button.textContent = busyText || '提交中…';
  }

  function unlockSubmitButton(button) {
    if (!button) {
      return;
    }
    var label = button.getAttribute('data-adm-label');
    if (label !== null) {
      button.textContent = label;
    }
    button.removeAttribute('data-adm-busy');
    button.removeAttribute('aria-busy');
    button.disabled = false;
  }

  function restoreSubmitLocks() {
    toArray(document.querySelectorAll('[data-adm-busy="1"]')).forEach(unlockSubmitButton);
    // 清理为禁用按钮补的隐藏字段（bfcache 返回时表单还在同一页）
    toArray(document.querySelectorAll('input[data-adm-submit-proxy]')).forEach(function (input) {
      if (input.parentNode) {
        input.parentNode.removeChild(input);
      }
    });
  }

  var lastSubmitButton = null;

  function submitButtonOf(target) {
    if (!target || !target.closest) {
      return null;
    }
    var btn = target.closest('button');
    if (!btn || !btn.form) {
      return null;
    }
    var type = String(btn.getAttribute('type') || '').toLowerCase();
    if (type && type !== 'submit') {
      return null;
    }
    return btn;
  }

  // 表单提交锁：提交事件只在浏览器校验通过、现有 confirm 确认后触发；
  // 此时立即禁用提交按钮并显示「提交中…」，防双击重复群发/重复建活动。
  // 带 name 的提交按钮（如广播 send/preview）禁用前补隐藏字段，避免禁用后丢按钮值。
  // data-adm-temp-form 走 fetch，由 initTempPassword 自己管理并在失败时恢复。
  function initFormSubmitLock() {
    document.addEventListener('click', function (event) {
      lastSubmitButton = submitButtonOf(event.target);
    }, false);
    document.addEventListener('submit', function (event) {
      var form = event.target;
      if (!form || form.tagName !== 'FORM') {
        return;
      }
      var method = String(form.getAttribute('method') || 'get').toLowerCase();
      if (method !== 'post') {
        return;
      }
      if (form.hasAttribute('data-adm-temp-form')) {
        return;
      }
      var submitter = event.submitter || lastSubmitButton || null;
      lastSubmitButton = null;
      if (!submitter || submitter.tagName !== 'BUTTON' || submitter.form !== form) {
        var active = document.activeElement;
        if (active && active.tagName === 'BUTTON' && active.type === 'submit' && active.form === form) {
          submitter = active;
        } else {
          submitter = form.querySelector('button[type="submit"], button:not([type])');
        }
      }
      if (submitter && submitter.tagName === 'BUTTON') {
        var name = submitter.getAttribute('name');
        if (name) {
          try {
            var proxy = document.createElement('input');
            proxy.type = 'hidden';
            proxy.name = name;
            proxy.value = submitter.getAttribute('value') || '';
            proxy.setAttribute('data-adm-submit-proxy', '1');
            form.appendChild(proxy);
          } catch (e) {}
        }
        lockSubmitButton(submitter, '提交中…');
      }
    }, false);
    // 后退/前进恢复页面（bfcache）时，把上次提交中禁用的按钮还原
    window.addEventListener('pageshow', restoreSubmitLocks);
  }

  function fallbackCopyText(value) {
    var ok = false;
    var ta = null;
    try {
      ta = document.createElement('textarea');
      ta.className = 'admin-copy-proxy';
      ta.value = value;
      ta.setAttribute('readonly', '');
      document.body.appendChild(ta);
      ta.select();
      try { ta.setSelectionRange(0, value.length); } catch (e) {}
      ok = document.execCommand('copy');
    } catch (e) {
      ok = false;
    }
    try {
      if (ta && ta.parentNode) {
        ta.parentNode.removeChild(ta);
      }
    } catch (e) {}
    return ok;
  }

  function writeClipboard(value, onOk, onFail) {
    function fallback() {
      if (fallbackCopyText(value)) {
        onOk();
      } else {
        onFail();
      }
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(value).then(onOk, fallback);
    } else {
      fallback();
    }
  }

  /* ------------------------------------------------------------------------
     二次确认 + 复制签到码
     ---------------------------------------------------------------------- */
  function initConfirm() {
    document.addEventListener('click', function (event) {
      var target = event.target;
      if (!target || !target.closest) {
        return;
      }
      var trigger = target.closest('[data-adm-confirm]');
      if (!trigger) {
        return;
      }
      var message = trigger.getAttribute('data-adm-confirm');
      if (message && !window.confirm(message)) {
        event.preventDefault();
        event.stopPropagation();
      }
    }, true);
  }

  function initCopy() {
    toArray(document.querySelectorAll('[data-adm-copy]')).forEach(function (button) {
      button.addEventListener('click', function () {
        var value = button.getAttribute('data-adm-copy') || '';
        var label = button.getAttribute('data-adm-copy-label') || '复制签到码';
        var timer = null;
        function reset() {
          if (timer) {
            window.clearTimeout(timer);
            timer = null;
          }
          button.textContent = label;
        }
        writeClipboard(value, function () {
          button.textContent = '已复制';
          if (timer) window.clearTimeout(timer);
          timer = window.setTimeout(reset, 1600);
        }, function () {
          // clipboard API 被拒/不可用且 execCommand 也失败：toast 提示并短显失败态
          showToast('复制失败，请长按或手动复制');
          button.textContent = '复制失败';
          if (timer) window.clearTimeout(timer);
          timer = window.setTimeout(reset, 2200);
        });
      });
    });
  }

  /* ------------------------------------------------------------------------
     临时密码：POST 改为 fetch 调用 API，结果就地显示一次；刷新不重发。
     表单保持可提交（无 JS 时服务端 303 回列表页，密码经一次性 token 显示）。
     ---------------------------------------------------------------------- */
  function initTempPassword() {
    var forms = toArray(document.querySelectorAll('[data-adm-temp-form]'));
    if (!forms.length || !window.fetch || !window.FormData) {
      return;
    }
    forms.forEach(function (form) {
      form.addEventListener('submit', function (event) {
        event.preventDefault();
        var id = form.getAttribute('data-user-id') || '';
        var name = form.getAttribute('data-user-name') || '该用户';
        var csrf = form.querySelector('input[name="csrf_token"]');
        var button = form.querySelector('button[type="submit"]');
        var scope = form.closest ? (form.closest('[data-adm-temp-scope]') || document) : document;
        var box = scope.querySelector('[data-adm-temp-result]');
        if (!id || !csrf || !csrf.value) {
          return;
        }
        lockSubmitButton(button, '生成中…');
        if (box) {
          box.hidden = true;
          box.textContent = '';
        }
        window.fetch('/api/admin/users/' + encodeURIComponent(id) + '/temp-password', {
          method: 'POST',
          credentials: 'same-origin',
          headers: {
            'X-CSRF-Token': csrf.value,
            'Accept': 'application/json'
          }
        }).then(function (response) {
          return response.json().then(function (body) {
            return { ok: response.ok, body: body };
          }, function () {
            return { ok: false, body: null };
          });
        }).then(function (result) {
          var body = result.body || {};
          if (!result.ok || !body.temp_password) {
            throw new Error((body.error && body.error.message) || '生成临时密码失败，请稍后再试。');
          }
          if (box) {
            renderTempPassword(box, name, body.temp_password, body.expires_at);
          }
        }).catch(function (err) {
          if (box) {
            box.textContent = (err && err.message) || '生成临时密码失败，请稍后再试。';
            box.className = 'admin-temp-inline is-error';
            box.hidden = false;
          }
        }).then(function () {
          // 失败返回/成功返回同一页面：恢复按钮文案与可点状态
          unlockSubmitButton(button);
        });
      });
    });
  }

  function renderTempPassword(box, name, password, expiresAt) {
    var title = document.createElement('strong');
    title.textContent = '临时密码（只显示这一次）';
    var code = document.createElement('code');
    code.textContent = password;
    var hint = document.createElement('span');
    var when = '';
    if (expiresAt) {
      var date = new Date(expiresAt);
      if (!isNaN(date.getTime())) {
        when = '有效至 ' + date.toLocaleString('zh-CN', { hour12: false }) + '。';
      }
    }
    hint.textContent = when + '请立即转交 ' + name + '；对方登录后必须修改密码。刷新页面不会再次显示。';
    box.textContent = '';
    box.appendChild(title);
    box.appendChild(code);
    box.appendChild(hint);
    box.className = 'admin-temp-inline';
    box.hidden = false;
  }

  function boot() {
    initActivityFilters();
    initTabs();
    initSigninStats();
    initSigninPagination();
    initConfirm();
    initFormSubmitLock();
    initCopy();
    initTempPassword();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', boot);
  } else {
    boot();
  }
})();
