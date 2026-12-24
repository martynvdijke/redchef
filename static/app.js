// RedChef — Auth-Aware Feed Client

const API = {
  me: '/api/auth/me',
  authConfig: '/api/auth/config',
  login: '/api/auth/login',
  register: '/api/auth/register',
  logout: '/api/auth/logout',
  forgot: '/api/auth/forgot',
  reset: '/api/auth/reset',
  posts: '/api/posts',
  unlock: '/api/pay/unlock',
  payItem: '/api/pay/item',
  analytics: '/api/settings/analytics',
  favourites: '/api/favourites',
  notifConfig: '/api/notifications/config',
  notifPrefs: '/api/notifications/preferences',
  notifStream: '/api/notifications/stream',
  notifWebPush: '/api/notifications/web-push',
};

let currentUser = null;
let posts = [];
let currentTab = 'posts';

// ── DOM refs ──
const $ = id => document.getElementById(id);

// ── API token (for public API only — in-app actions use session cookie) ──
const API_TOKEN_KEY = 'redchef_api_token';

function getStoredApiToken() {
  return localStorage.getItem(API_TOKEN_KEY) || '';
}

// Kept for external/public API callers that want to attach a token.
// In-app mutations (comments, favourites, tips, pay) use plain fetch — no token needed.
function authedFetch(url, opts = {}) {
  const token = getStoredApiToken();
  const headers = Object.assign({}, opts.headers || {});
  if (token) headers['Authorization'] = 'Bearer ' + token;
  return fetch(url, Object.assign({}, opts, { headers }));
}

// ── Escape ──
function escapeHtml(str) {
  const div = document.createElement('div');
  div.textContent = str;
  return div.innerHTML;
}

// ── Auth ──

async function checkOIDC() {
  try {
    const res = await fetch('/api/auth/oidc/status');
    const data = await res.json();
    const wrap = document.getElementById('oidc-login-wrap');
    if (wrap) wrap.style.display = data.enabled ? 'block' : 'none';
  } catch (_) {}
}

// Demo login is opt-in on the server; never hardcode credentials here.
let demoConfig = null;

async function checkDemoConfig() {
  try {
    const res = await fetch(API.authConfig);
    const data = await res.json();
    const demo = data && data.demo;
    if (!demo || !demo.enabled || !demo.email || !demo.password) return;
    demoConfig = { email: demo.email, password: demo.password };
    const wrap = $('demo-login-wrap');
    const hint = $('demo-login-hint');
    if (hint) hint.textContent = 'Email: ' + demo.email;
    if (wrap) wrap.style.display = 'block';
  } catch (_) {
    // Self-hosted instances without a demo account: stay hidden.
  }
}

function useDemoLogin() {
  if (!demoConfig) return;
  $('login-error').textContent = '';
  $('login-email').value = demoConfig.email;
  $('login-password').value = demoConfig.password;
  $('login-form').requestSubmit();
}

async function checkAuth() {
  try {
    const res = await fetch(API.me);
    const data = await res.json();
    if (data.authenticated) {
      currentUser = data;
      showLoggedIn();
    } else {
      showLoggedOut();
    }
  } catch (_) {
    showLoggedOut();
  }
}

function showLoggedIn() {
  $('btn-login').style.display = 'none';
  $('btn-register').style.display = 'none';
  $('nav-user').style.display = 'flex';

  $('nav-email').textContent = currentUser.email;

  if (currentUser.paid || currentUser.role === 'admin') {
    $('nav-paid-badge').style.display = 'inline-flex';
    $('paywall-banner').style.display = 'none';
  } else {
    $('nav-paid-badge').style.display = 'none';
    $('paywall-banner').style.display = 'block';
  }

  $('tab-favourites').style.display = 'inline-flex';

  if (currentUser.role === 'admin') {
    $('nav-admin-link').style.display = 'inline-flex';
  } else {
    $('nav-admin-link').style.display = 'none';
  }

  initNotifications();
}

function showLoggedOut() {
  $('btn-login').style.display = 'inline-flex';
  $('btn-register').style.display = 'inline-flex';
  $('nav-user').style.display = 'none';
  $('paywall-banner').style.display = 'none';
  $('tab-favourites').style.display = 'none';
  currentUser = null;
  teardownNotifications();
}

// Only same-origin absolute paths are accepted as a post-login return target.
function nextRedirectPath() {
  const raw = new URLSearchParams(window.location.search).get('next');
  if (!raw || !raw.startsWith('/') || raw.startsWith('//') || raw.startsWith('/\\')) return null;
  return raw;
}

async function handleLogin(e) {
  e.preventDefault();
  const email = $('login-email').value.trim();
  const password = $('login-password').value;
  const err = $('login-error');

  err.textContent = '';
  if (!email || !password) { err.textContent = 'All fields required'; return; }

  try {
    const res = await fetch(API.login, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ email, password }),
    });
    const data = await res.json();
    if (!res.ok) { err.textContent = data.error || 'Login failed'; return; }

    closeLoginModal();
    $('login-email').value = '';
    $('login-password').value = '';
    await checkAuth();
    const next = nextRedirectPath();
    if (next) { window.location.assign(next); return; }
    loadContent();
  } catch (_) {
    err.textContent = 'Network error — is the server running?';
  }
}

async function handleRegister(e) {
  e.preventDefault();
  const email = $('register-email').value.trim();
  const password = $('register-password').value;
  const confirm = $('register-confirm').value;
  const err = $('register-error');

  err.textContent = '';
  if (!email) { err.textContent = 'Email is required'; return; }
  if (!email.includes('@')) { err.textContent = 'Enter a valid email'; return; }
  if (password.length < 6) { err.textContent = 'Password must be at least 6 characters'; return; }
  if (password !== confirm) { err.textContent = 'Passwords do not match'; return; }

  try {
    const res = await fetch(API.register, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ email, password, confirm_password: confirm }),
    });
    const data = await res.json();
    if (!res.ok) { err.textContent = data.error || 'Registration failed'; return; }

    closeRegisterModal();
    $('register-email').value = '';
    $('register-password').value = '';
    $('register-confirm').value = '';
    await checkAuth();
    loadContent();
    showToast('✅ Account created! Welcome to the kitchen.');
  } catch (_) {
    err.textContent = 'Network error';
  }
}

async function handleLogout() {
  try {
    await fetch(API.logout, { method: 'POST' });
  } catch (_) {}
  currentUser = null;
  showLoggedOut();
  loadContent();
}

// ── Modal manager (dialog semantics, focus trap/restore, Escape) ──

const modalStack = [];
let modalKeyHandlerBound = false;

function getFocusableElements(container) {
  return Array.from(container.querySelectorAll(
    'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'
  )).filter(el => el.getClientRects().length > 0);
}

function ensureModalKeyHandler() {
  if (modalKeyHandlerBound) return;
  modalKeyHandlerBound = true;
  document.addEventListener('keydown', (e) => {
    if (!modalStack.length) return;
    const top = modalStack[modalStack.length - 1];
    if (e.key === 'Escape') {
      e.preventDefault();
      if (top.onClose) top.onClose();
      else closeModal(top.el);
      return;
    }
    if (e.key !== 'Tab') return;
    const focusables = getFocusableElements(top.el);
    if (!focusables.length) {
      e.preventDefault();
      top.el.focus({ preventScroll: true });
      return;
    }
    const first = focusables[0];
    const last = focusables[focusables.length - 1];
    const active = document.activeElement;
    if (e.shiftKey) {
      if (active === first || !top.el.contains(active)) {
        e.preventDefault();
        last.focus({ preventScroll: true });
      }
    } else if (active === last || !top.el.contains(active)) {
      e.preventDefault();
      first.focus({ preventScroll: true });
    }
  });
}

function openModal(overlay, opts = {}) {
  if (!overlay) return;
  const existing = modalStack.find(m => m.el === overlay);
  if (existing) {
    if (opts.onClose) existing.onClose = opts.onClose;
    overlay.style.display = 'flex';
    return;
  }
  const restoreTo = document.activeElement;
  modalStack.push({ el: overlay, restoreTo, onClose: opts.onClose || null });
  ensureModalKeyHandler();
  overlay.style.display = 'flex';
  overlay.setAttribute('aria-hidden', 'false');
  const focusables = getFocusableElements(overlay);
  if (!focusables.length && !overlay.hasAttribute('tabindex')) {
    overlay.setAttribute('tabindex', '-1');
  }
  const target = focusables.find(el => !el.classList.contains('modal-close')) || focusables[0] || overlay;
  target.focus({ preventScroll: true });
}

function closeModal(overlay, opts = {}) {
  if (!overlay) return;
  const idx = modalStack.findIndex(m => m.el === overlay);
  overlay.style.display = 'none';
  overlay.setAttribute('aria-hidden', 'true');
  if (idx === -1) return;
  const entry = modalStack.splice(idx, 1)[0];
  if (!opts.skipRestore && entry.restoreTo && typeof entry.restoreTo.focus === 'function' && document.contains(entry.restoreTo)) {
    entry.restoreTo.focus({ preventScroll: true });
  }
}

// ── Forgot / Reset Password ──

function openForgotModal() {
  closeLoginModal();
  const form = $('forgot-form');
  // Restore the form if it was replaced by the success state
  if (form.querySelector('.auth-success')) {
    form.innerHTML = `
      <div class="form-group">
        <label>Email</label>
        <input type="email" id="forgot-email" placeholder="your@email.com" autocomplete="email" required>
      </div>
      <button type="submit" class="btn-primary">Send Reset Link</button>
      <div class="auth-error" id="forgot-error"></div>
    `;
    $('forgot-form').addEventListener('submit', handleForgot);
  }
  $('forgot-error').textContent = '';
  $('forgot-email').value = '';
  openModal($('forgot-modal'), { onClose: closeForgotModal });
}

function closeForgotModal() {
  closeModal($('forgot-modal'));
}

async function handleForgot(e) {
  e.preventDefault();
  const email = $('forgot-email').value.trim();
  const err = $('forgot-error');

  err.textContent = '';
  if (!email || !email.includes('@')) { err.textContent = 'Enter a valid email'; return; }

  const btn = e.target.querySelector('button[type="submit"]');
  if (btn) { btn.disabled = true; btn.textContent = 'Sending...'; }

  try {
    const res = await fetch(API.forgot, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ email }),
    });
    const data = await res.json();
    if (!res.ok) { err.textContent = data.error || 'Request failed'; return; }

    // Always show the same message so accounts can't be enumerated
    $('forgot-form').innerHTML = `
      <div class="auth-success">
        <div style="font-size:2rem;margin-bottom:8px;">📬</div>
        <p>If an account exists for <strong>${escapeHtml(email)}</strong>, a reset link is on its way. Check your inbox (and spam folder).</p>
      </div>
    `;
  } catch (_) {
    err.textContent = 'Network error — is the server running?';
  } finally {
    if (btn) { btn.disabled = false; btn.textContent = 'Send Reset Link'; }
  }
}

function openResetModal() {
  $('reset-error').textContent = '';
  openModal($('reset-modal'), { onClose: closeResetModal });
}

function closeResetModal() {
  closeModal($('reset-modal'));
}

async function handleReset(e) {
  e.preventDefault();
  const token = new URLSearchParams(window.location.search).get('token') || '';
  const password = $('reset-password').value;
  const confirm = $('reset-confirm').value;
  const err = $('reset-error');

  err.textContent = '';
  if (!token) { err.textContent = 'Missing reset token. Request a new link.'; return; }
  if (password.length < 6) { err.textContent = 'Password must be at least 6 characters'; return; }
  if (password !== confirm) { err.textContent = 'Passwords do not match'; return; }

  try {
    const res = await fetch(API.reset, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ token, password, confirm_password: confirm }),
    });
    const data = await res.json();
    if (!res.ok) { err.textContent = data.error || 'Reset failed'; return; }

    closeResetModal();
    // Remove the token from the URL so it doesn't linger in history
    history.replaceState({}, '', window.location.pathname);
    showToast('🔑 Password updated! Sign in with your new password.');
    openLoginModal();
  } catch (_) {
    err.textContent = 'Network error — is the server running?';
  }
}

// ── Modals ──

function openLoginModal() {
  $('login-error').textContent = '';
  openModal($('login-modal'), { onClose: closeLoginModal });
}

function closeLoginModal() {
  closeModal($('login-modal'));
}

function openRegisterModal() {
  $('register-error').textContent = '';
  openModal($('register-modal'), { onClose: closeRegisterModal });
}

function closeRegisterModal() {
  closeModal($('register-modal'));
}

// ── Paywall (mock iDEAL — always succeeds) ──

let purchaseMode = 'subscription'; // 'subscription' | 'item'
let purchasePostId = null;

function handleUnlock() {
  if (!currentUser) {
    openLoginModal();
    return;
  }
  purchaseMode = 'subscription';
  purchasePostId = null;
  openIdealModal();
}

function buyItem(postId, mediaType) {
  if (!currentUser) {
    openLoginModal();
    return;
  }
  purchaseMode = 'item';
  purchasePostId = postId;
  const label = mediaType === 'video' ? '€0,20' : '€0,05';
  const itemLabel = mediaType === 'video' ? 'video' : 'foto';
  $('modal-icon').textContent = '🔓';
  $('modal-title').textContent = 'Ontgrendel deze ' + itemLabel;
  $('modal-subtitle').innerHTML = `Betaal <strong>${label}</strong> — eenmalig, direct toegang`;
  $('modal-btn-text').textContent = `Betaal ${label} met iDEAL`;
  openIdealModal();
}

function openIdealModal() {
  if (purchaseMode === 'subscription') {
    $('modal-icon').textContent = '👑';
    $('modal-title').textContent = 'Word Royal Member';
    $('modal-subtitle').innerHTML = 'Onbeperkt toegang voor <strong>€4,99/maand</strong>';
    $('modal-btn-text').textContent = 'Betaal €4,99 met iDEAL';
  }
  $('bank-select').value = '';
  openModal($('ideal-modal'), { onClose: closeIdealModal });
}

function closeIdealModal() {
  closeModal($('ideal-modal'));
  purchaseMode = 'subscription';
  purchasePostId = null;
}

async function handleIdealSubmit(e) {
  e.preventDefault();

  const bank = $('bank-select').value;
  if (!bank) {
    showToast('❌ Selecteer een bank om te betalen.', true);
    return;
  }

  const isItem = purchaseMode === 'item' && purchasePostId;
  const payBtn = $('ideal-pay-btn');
  payBtn.disabled = true;
  $('modal-btn-text').textContent = `Verwerken via ${bank}...`;

  try {
    const res = await fetch(isItem ? API.payItem : API.unlock, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(isItem ? { bank, post_id: purchasePostId } : { bank }),
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.error || 'Failed');

    closeIdealModal();
    showToast((isItem ? '🏦 ' : '👑 ') + data.message);
    if (!isItem) {
      currentUser.paid = true;
      showLoggedIn();
    }
    loadContent();
  } catch (err) {
    showToast('❌ Betaling mislukt — probeer het opnieuw.', true);
  } finally {
    payBtn.disabled = false;
    $('modal-btn-text').textContent = 'Betaal €4,99 met iDEAL';
  }
}

// ── Feed ──

// ── Pagination & discovery state ──

const PAGE_SIZE = 24;
let pagination = { offset: 0, total: 0 };
let tagsLoaded = false;

async function loadTags() {
  if (tagsLoaded) return;
  try {
    const res = await fetch(API.tags || '/api/tags');
    if (!res.ok) return;
    const tags = await res.json();
    const select = $('filter-tag');
    const current = select.value;
    select.innerHTML = '<option value="">All Tags</option>' + tags.map(tag =>
      `<option value="${escapeHtml(tag.name)}">${escapeHtml(tag.name)} (${tag.count})</option>`
    ).join('');
    select.value = current;
    tagsLoaded = true;
  } catch (_) { /* tag filter is optional */ }
}

function updatePaginationUI() {
  const bar = $('pagination-bar');
  const total = pagination.total;
  const showingAll = posts.length >= total; // single page
  if (currentTab === 'favourites' || total <= PAGE_SIZE || showingAll) {
    bar.style.display = 'none';
    return;
  }
  bar.style.display = 'flex';
  const from = pagination.offset + 1;
  const to = pagination.offset + posts.length;
  $('pagination-info').textContent = `${from}–${to} of ${total}`;
  $('btn-page-prev').disabled = pagination.offset <= 0;
  $('btn-page-next').disabled = to >= total;
}

function pagePrev() {
  pagination.offset = Math.max(0, pagination.offset - PAGE_SIZE);
  loadContent();
  window.scrollTo({ top: 0, behavior: 'smooth' });
}

function pageNext() {
  pagination.offset += PAGE_SIZE;
  loadContent();
  window.scrollTo({ top: 0, behavior: 'smooth' });
}

async function loadContent() {
  const feed = $('feed');

  // Shared single-post view (/posts/{id})
  const sharedMatch = window.location.pathname.match(/^\/posts\/(\d+)$/);
  if (sharedMatch) {
    await loadSinglePost(parseInt(sharedMatch[1], 10));
    return;
  }

  loadTags();

  const params = new URLSearchParams();

  const sort = $('filter-sort').value;
  const type = $('filter-type').value;
  const dateFrom = $('filter-date-from').value;
  const dateTo = $('filter-date-to').value;
  const q = $('filter-q') ? $('filter-q').value.trim() : '';
  const tag = $('filter-tag') ? $('filter-tag').value : '';

  if (sort && sort !== 'newest') params.set('sort', sort);
  if (type) params.set('type', type);
  if (dateFrom) params.set('date_from', dateFrom);
  if (dateTo) params.set('date_to', dateTo);
  if (q) params.set('q', q);
  if (tag) params.set('tag', tag);

  try {
    let url;
    let totalCount = null;
    if (currentTab === 'favourites') {
      url = API.favourites;
    } else {
      if (pagination.offset > 0) params.set('offset', String(pagination.offset));
      url = API.posts + (params.toString() ? '?' + params.toString() : '');
    }
    const res = await fetch(url);
    if (!res.ok) throw new Error('Failed to load');
    posts = await res.json();
    if (res.headers.get('X-Total-Count')) {
      totalCount = parseInt(res.headers.get('X-Total-Count'), 10);
    }

    $('stat-posts').textContent = totalCount !== null ? totalCount : posts.length;
    if (totalCount !== null) {
      pagination.total = totalCount;
    } else {
      pagination.total = posts.length;
    }

    if (currentTab === 'media') {
      renderMediaView();
    } else if (currentTab === 'favourites') {
      renderPostsView();
    } else {
      renderPostsView();
    }
    updatePaginationUI();
  } catch (err) {
    feed.innerHTML = `
      <div class="empty-state">
        <div class="empty-icon">😰</div>
        <p>Couldn't reach the Chef's kitchen. Try again later!</p>
      </div>
    `;
  }
}

function renderPostsView() {
  const feed = $('feed');

  if (posts.length === 0) {
    const emptyMsg = currentTab === 'favourites'
      ? 'No favourites yet. ❤️ posts to save them here!'
      : 'The Chef is still cooking... Check back soon for some sizzling content!';
    feed.innerHTML = `
      <div class="empty-state">
        <div class="empty-icon">${currentTab === 'favourites' ? '❤️' : '🍳'}</div>
        <p>${emptyMsg}</p>
      </div>
    `;
    return;
  }

  const isPaid = currentUser && (currentUser.paid || currentUser.role === 'admin');

  feed.innerHTML = posts.map((post, idx) => {
    const unlocked = post.unlocked !== undefined ? post.unlocked : (!post.locked || isPaid);
    const mediaUrl = `/uploads/${post.filename}`;
    const thumbnailUrl = post.thumbnail && post.thumbnail !== post.filename
      ? `/uploads/${post.thumbnail}`
      : mediaUrl;
    const date = new Date(post.created_at).toLocaleDateString('en-US', {
      year: 'numeric', month: 'short', day: 'numeric'
    });
    const postUrl = window.location.origin + '/posts/' + post.id;

    let mediaHtml;
    if (post.processing) {
      mediaHtml = `
        <div class="post-media" style="background:#111;display:flex;align-items:center;justify-content:center;min-height:200px;">
          <div style="text-align:center;padding:2rem;">
            <div style="font-size:2rem;margin-bottom:8px;">⏳</div>
            <div style="color:#888;font-size:0.85rem;">Processing media...</div>
          </div>
        </div>
      `;
    } else if (post.locked && !unlocked) {
      const itemPrice = post.media_type === 'video' ? '€0,20' : '€0,05';
      const itemLabel = post.media_type === 'video' ? 'video' : 'foto';
      mediaHtml = `
        <div class="post-media-locked">
          <img class="post-media-blur" src="${thumbnailUrl}" alt="" loading="lazy"
               onerror="this.style.display='none';this.parentElement.style.background='#222'">
          <div class="post-locked-overlay">
            <div class="post-locked-icon">🔒</div>
            <div class="post-locked-text">Alleen voor leden</div>
            <button class="post-locked-btn" onclick="buyItem(${post.id}, '${post.media_type}')">Koop deze ${itemLabel} — ${itemPrice}</button>
            <button class="post-locked-sub" onclick="handleUnlock()">👑 Word lid — €4,99/maand</button>
          </div>
        </div>
      `;
    } else if (post.media_type === 'video') {
      mediaHtml = `
        <div class="post-media">
          <video controls preload="metadata">
            <source src="${mediaUrl}" type="video/mp4">
          </video>
        </div>
      `;
    } else {
      mediaHtml = `
        <div class="post-media">
          <img src="${mediaUrl}" alt="${escapeHtml(post.title)}" loading="lazy"
               role="button" tabindex="0" aria-label="Open image: ${escapeHtml(post.title).replace(/"/g, '&quot;')}"
               onclick="openLightbox(this.src, this.alt)"
               onkeydown="if(event.key==='Enter'||event.key===' '){event.preventDefault();openLightbox(this.src,this.alt);}"
               onerror="this.style.display='none';this.parentElement.style.background='#222'">
        </div>
      `;
    }

    // Linked posts series navigation
    let linkedHtml = '';
    if (post.linked_posts && post.linked_posts.length > 0) {
      linkedHtml = `
        <div class="linked-posts">
          <span class="linked-posts-label">📎 Part of this series:</span>
          ${post.linked_posts.map(lp => `
            <a href="/posts/${lp.linked_post_id}" class="linked-post-link" data-id="${lp.linked_post_id}">${escapeHtml(lp.linked_title)}</a>
          `).join('')}
        </div>
      `;
    }

    // Heart icon state
    const heartIcon = post.favourited ? '❤️' : '🤍';
    const heartClass = post.favourited ? 'action-btn active' : 'action-btn';

    // Tag chips
    let tagsHtml = '';
    if (post.tags && post.tags.length > 0) {
      tagsHtml = `
        <div class="post-tags">
          ${post.tags.map(tag => `<a class="post-tag" href="/?tag=${encodeURIComponent(tag)}" onclick="filterByTag('${escapeHtml(tag)}');return false;">#${escapeHtml(tag)}</a>`).join('')}
        </div>
      `;
    }

    // Recipe card (only when unlocked — locked posts never carry the data)
    let recipeHtml = '';
    if (unlocked && post.recipe && recipeHasContent(post.recipe)) {
      recipeHtml = renderRecipeCard(post.recipe);
    }

    return `
      <div class="post-card" data-post-id="${post.id}">
        <div class="post-header">
          <div class="post-header-avatar">🍳</div>
          <div class="post-header-info">
            <div class="post-header-name">
              Red Copper Chef
              <span class="verified-badge" title="Verified Chef">✓</span>
            </div>
            <div class="post-header-date">${date}</div>
          </div>
        </div>
        <div class="post-caption">
          <div class="post-title">${escapeHtml(post.title)}</div>
          ${post.description ? `<div class="post-desc">${escapeHtml(post.description)}</div>` : ''}
        </div>
        ${tagsHtml}
        ${mediaHtml}
        ${recipeHtml}
        ${linkedHtml}
        <div class="post-actions">
          <button type="button" class="action-btn" onclick="toggleComments(${post.id}, this)" aria-label="Comments" aria-pressed="false" aria-expanded="false" aria-controls="comments-${post.id}">
            <span class="action-icon" aria-hidden="true">💬</span>
            <span class="action-count" data-comment-count="${post.id}">0</span>
          </button>
          <button type="button" class="${heartClass}" onclick="handleFavourite(${post.id}, this)" aria-label="Favourite" aria-pressed="${post.favourited ? 'true' : 'false'}">
            <span class="action-icon" aria-hidden="true">${heartIcon}</span>
            <span class="action-count" data-fav-count="${post.id}">${post.favourite_count || 0}</span>
          </button>
          <button type="button" class="action-btn" onclick="openTipModal(${post.id})" aria-label="Send a tip" ${!currentUser ? 'disabled' : ''}>
            <span class="action-icon" aria-hidden="true">💸</span>
            <span class="action-count" data-tip-count="${post.id}">${post.tip_count || 0}</span>
          </button>
          <button type="button" class="action-btn" onclick="handleWhatsAppShare('${escapeHtml(post.title)}', ${post.id})" aria-label="Share on WhatsApp">
            <span class="action-icon" aria-hidden="true">📱</span>
          </button>
        </div>
        <div class="comments-section" id="comments-${post.id}" style="display:none;">
          <div class="comments-loading" id="comments-loading-${post.id}">Loading comments...</div>
          <div class="comments-list" id="comments-list-${post.id}"></div>
          ${currentUser ? `
            <div class="comment-form">
              <textarea class="comment-input" id="comment-input-${post.id}" placeholder="Write a comment..." rows="2"></textarea>
              <button class="filter-btn" onclick="submitComment(${post.id})">Post</button>
            </div>
          ` : `
            <div class="comment-login-msg"><a onclick="openLoginModal()">Sign in</a> to leave a comment</div>
          `}
        </div>
      </div>
    `;
  }).join('');

  // Load comment counts for all posts
  posts.forEach(post => loadCommentCount(post.id));
}

// ── Recipe card ──

function recipeHasContent(recipe) {
  return (recipe.ingredients && recipe.ingredients.length > 0) ||
         (recipe.steps && recipe.steps.length > 0) ||
         recipe.servings > 0 || recipe.prep_minutes > 0 || recipe.cook_minutes > 0;
}

function renderRecipeCard(recipe) {
  const times = [];
  if (recipe.prep_minutes > 0) times.push(`⏱️ Prep: ${recipe.prep_minutes} min`);
  if (recipe.cook_minutes > 0) times.push(`🔥 Cook: ${recipe.cook_minutes} min`);
  if (recipe.servings > 0) times.push(`🍽️ Servings: ${recipe.servings}`);

  let ingredientsHtml = '';
  if (recipe.ingredients && recipe.ingredients.length > 0) {
    ingredientsHtml = `
      <div class="recipe-section">
        <h4 class="recipe-heading">🧺 Ingredients</h4>
        <ul class="recipe-ingredients">
          ${recipe.ingredients.map(item => `<li>${escapeHtml(item)}</li>`).join('')}
        </ul>
      </div>
    `;
  }

  let stepsHtml = '';
  if (recipe.steps && recipe.steps.length > 0) {
    stepsHtml = `
      <div class="recipe-section">
        <h4 class="recipe-heading">👨‍🍳 Steps</h4>
        <ol class="recipe-steps">
          ${recipe.steps.map(step => `<li>${escapeHtml(step)}</li>`).join('')}
        </ol>
      </div>
    `;
  }

  return `
    <div class="recipe-card">
      <h3 class="recipe-title">📋 Recipe</h3>
      ${times.length > 0 ? `<div class="recipe-times">${times.map(t => `<span class="recipe-time">${t}</span>`).join('')}</div>` : ''}
      ${ingredientsHtml}
      ${stepsHtml}
    </div>
  `;
}

function filterByTag(tag) {
  const tagSelect = $('filter-tag');
  if (tagSelect) {
    // Ensure the option exists before selecting it
    if (![...tagSelect.options].some(opt => opt.value === tag)) {
      const opt = document.createElement('option');
      opt.value = tag;
      opt.textContent = '#' + tag;
      tagSelect.appendChild(opt);
    }
    tagSelect.value = tag;
  }
  pagination.offset = 0;
  switchTab('posts');
}

// ── Shared single-post view ──

async function loadSinglePost(postId) {
  const feed = $('feed');
  try {
    const res = await fetch(API.posts + '/' + postId);
    if (!res.ok) throw new Error('Not found');
    const post = await res.json();

    posts = [post];
    $('stat-posts').textContent = '1';

    // Hide feed controls in single-post mode
    const filterBar = document.querySelector('.filter-bar');
    const tabsBar = document.querySelector('.tabs-bar');
    if (filterBar) filterBar.style.display = 'none';
    if (tabsBar) tabsBar.style.display = 'none';

    renderPostsView();
    feed.insertAdjacentHTML('afterbegin',
      '<div style="margin-bottom:1rem;"><a class="filter-btn" style="text-decoration:none;" href="/">← Alle posts bekijken</a></div>');
  } catch (_) {
    feed.innerHTML = `
      <div class="empty-state">
        <div class="empty-icon">🔍</div>
        <p>Deze post bestaat niet (meer).</p>
        <p style="margin-top:1rem;"><a class="filter-btn" style="text-decoration:none;" href="/">← Terug naar de feed</a></p>
      </div>
    `;
  }
}

// ── Favourites ──

async function handleFavourite(postId, btn) {
  if (!currentUser) { openLoginModal(); return; }
  try {
    const res = await fetch('/api/posts/' + postId + '/favourite', { method: 'POST' });
    if (!res.ok) throw new Error('Failed');
    const data = await res.json();
    // Toggle heart icon
    const icon = btn.querySelector('.action-icon');
    icon.textContent = data.favourited ? '❤️' : '🤍';
    btn.classList.toggle('active', data.favourited);
    btn.setAttribute('aria-pressed', String(!!data.favourited));
    // Update count
    const countSpan = btn.querySelector('.action-count');
    countSpan.textContent = data.favourite_count;
  } catch (_) {
    showToast('❌ Failed to toggle favourite');
  }
}

// ── Tips ──

function openTipModal(postId) {
  if (!currentUser) { openLoginModal(); return; }

  // Remove existing tip modal if any
  const existing = document.getElementById('tip-modal');
  if (existing) { closeModal(existing); existing.remove(); }

  const overlay = document.createElement('div');
  overlay.className = 'auth-modal-overlay';
  overlay.id = 'tip-modal';
  overlay.setAttribute('role', 'dialog');
  overlay.setAttribute('aria-modal', 'true');
  overlay.setAttribute('aria-labelledby', 'tip-modal-title');
  overlay.innerHTML = `
    <div class="auth-modal" style="max-width:380px;">
      <button type="button" class="modal-close" aria-label="Close">✕</button>
      <h2 id="tip-modal-title">💸 Geef een fooi</h2>
      <p class="auth-subtitle">Waardeer de Chef met een kleine bijdrage</p>
      <div class="tip-presets" style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:1rem;justify-content:center;">
        <button class="tip-preset-btn" data-amount="100" style="padding:10px 18px;border:2px solid #444;border-radius:8px;background:#222;color:var(--white);font-size:1rem;cursor:pointer;transition:all 0.2s;">€1,00</button>
        <button class="tip-preset-btn" data-amount="250" style="padding:10px 18px;border:2px solid #444;border-radius:8px;background:#222;color:var(--white);font-size:1rem;cursor:pointer;transition:all 0.2s;">€2,50</button>
        <button class="tip-preset-btn" data-amount="500" style="padding:10px 18px;border:2px solid #444;border-radius:8px;background:#222;color:var(--white);font-size:1rem;cursor:pointer;transition:all 0.2s;">€5,00</button>
        <button class="tip-preset-btn" data-amount="1000" style="padding:10px 18px;border:2px solid #444;border-radius:8px;background:#222;color:var(--white);font-size:1rem;cursor:pointer;transition:all 0.2s;">€10,00</button>
      </div>
      <div class="form-group">
        <label>Of voer bedrag in (in centen)</label>
        <input type="number" id="tip-amount-input" min="1" step="1" value="100" placeholder="b.v. 100 = €1,00"
               style="width:100%;padding:12px 14px;border-radius:8px;border:1px solid #444;background:#222;color:var(--white);font-size:1.2rem;font-family:inherit;text-align:center;">
      </div>
      <button class="btn-primary" id="tip-send-btn" data-post-id="${postId}" style="margin-top:0;">💸 Verstuur fooi</button>
    </div>
  `;
  document.body.appendChild(overlay);

  const closeTip = () => {
    closeModal(overlay);
    overlay.remove();
  };
  openModal(overlay, { onClose: closeTip });
  overlay.querySelector('.modal-close').addEventListener('click', closeTip);

  // Click outside to close
  overlay.addEventListener('click', (e) => {
    if (e.target === overlay) closeTip();
  });

  // Preset button selection
  overlay.querySelectorAll('.tip-preset-btn').forEach(btn => {
    btn.addEventListener('click', () => {
      overlay.querySelectorAll('.tip-preset-btn').forEach(b => {
        b.style.borderColor = '#444';
        b.style.background = '#222';
      });
      btn.style.borderColor = 'var(--gold)';
      btn.style.background = 'rgba(245,197,24,0.15)';
      document.getElementById('tip-amount-input').value = btn.dataset.amount;
    });
  });

  // Submit
  document.getElementById('tip-send-btn').addEventListener('click', async () => {
    const amountCents = parseInt(document.getElementById('tip-amount-input').value);
    if (!amountCents || amountCents < 1) {
      showToast('❌ Voer een geldig bedrag in (minimaal 1 cent)');
      return;
    }
    await sendTip(postId, amountCents);
    closeTip();
  });
}

async function sendTip(postId, amountCents) {
  try {
    const res = await fetch('/api/posts/' + postId + '/tip', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ amount_cents: amountCents }),
    });
    if (!res.ok) {
      const data = await res.json();
      showToast('❌ ' + (data.error || 'Failed'));
      return;
    }
    const data = await res.json();
    // Update tip count in the feed by finding the button in the post card
    const postCard = document.querySelector(`.post-card[data-post-id="${postId}"]`);
    if (postCard) {
      const actionBtns = postCard.querySelectorAll('.action-btn');
      for (const btn of actionBtns) {
        const icon = btn.querySelector('.action-icon');
        if (icon && icon.textContent === '💸') {
          const countSpan = btn.querySelector('.action-count');
          if (countSpan) countSpan.textContent = data.tip_count;
        }
      }
    }
    showToast('🎉 Bedankt voor de fooi van ' + data.formatted + '!');
  } catch (_) {
    showToast('❌ Failed to send tip');
  }
}

// ── WhatsApp Share ──

function handleWhatsAppShare(title, postId) {
  const url = window.location.origin + '/posts/' + postId;
  const text = encodeURIComponent(title + '\n' + url);
  window.open('https://wa.me/?text=' + text, '_blank');
}

// ── Comments ──

async function loadCommentCount(postId) {
  try {
    const res = await fetch('/api/posts/' + postId + '/comments');
    if (!res.ok) return;
    const comments = await res.json();
    const countSpan = document.querySelector(`[data-comment-count="${postId}"]`);
    if (countSpan) countSpan.textContent = comments.length;
  } catch (_) {}
}

async function toggleComments(postId, btn) {
  const section = document.getElementById('comments-' + postId);
  if (!section) return;
  const isOpen = section.style.display !== 'none';
  section.style.display = isOpen ? 'none' : 'block';
  if (btn) {
    btn.setAttribute('aria-pressed', String(!isOpen));
    btn.setAttribute('aria-expanded', String(!isOpen));
  }
  if (!isOpen) {
    await loadComments(postId);
  }
}

async function loadComments(postId) {
  const list = document.getElementById('comments-list-' + postId);
  const loading = document.getElementById('comments-loading-' + postId);
  if (!list) return;
  try {
    if (loading) loading.style.display = 'block';
    const res = await fetch('/api/posts/' + postId + '/comments');
    if (!res.ok) throw new Error('Failed');
    const comments = await res.json();
    if (loading) loading.style.display = 'none';
    renderComments(postId, comments, list);
  } catch (_) {
    if (loading) loading.style.display = 'none';
    list.innerHTML = '<div class="comment-error">Failed to load comments.</div>';
  }
}

function renderComments(postId, comments, container) {
  if (comments.length === 0) {
    container.innerHTML = '<div class="comment-empty">No comments yet. Be the first!</div>';
    return;
  }

  // Build tree from flat list with parent_id
  const tree = {};
  const roots = [];
  comments.forEach(c => {
    tree[c.id] = { ...c, replies: [] };
  });
  comments.forEach(c => {
    if (c.parent_id && tree[c.parent_id]) {
      tree[c.parent_id].replies.push(tree[c.id]);
    } else {
      roots.push(tree[c.id]);
    }
  });

  function renderCommentNode(node, depth) {
    const indent = depth > 0 ? 'margin-left:' + (depth * 20) + 'px;' : '';
    return `
      <div class="comment" style="${indent}">
        <div class="comment-avatar">👤</div>
        <div class="comment-body">
          <div class="comment-author">${escapeHtml(node.username || 'User')}</div>
          <div class="comment-text">${escapeHtml(node.body)}</div>
          <div class="comment-meta">
            <span class="comment-date">${new Date(node.created_at).toLocaleDateString()}</span>
            ${currentUser ? `<a class="comment-reply-link" onclick="openReplyForm(${postId}, ${node.id})">Reply</a>` : ''}
          </div>
          ${node.replies.length > 0 ? node.replies.map(r => renderCommentNode(r, depth + 1)).join('') : ''}
        </div>
      </div>
    `;
  }

  container.innerHTML = roots.map(r => renderCommentNode(r, 0)).join('');
}

function openReplyForm(postId, parentId) {
  const list = document.getElementById('comments-list-' + postId);
  // Remove any existing reply forms
  list.querySelectorAll('.comment-reply-form').forEach(el => el.remove());

  const form = document.createElement('div');
  form.className = 'comment-reply-form';
  form.style.marginLeft = '40px';
  form.innerHTML = `
    <textarea class="comment-input" id="reply-input-${postId}-${parentId}" placeholder="Write a reply..." rows="2"></textarea>
    <div style="display:flex;gap:8px;margin-top:8px;">
      <button class="filter-btn" onclick="submitReply(${postId}, ${parentId})">Reply</button>
      <button class="filter-btn" style="background:#555;" onclick="this.parentElement.parentElement.remove()">Cancel</button>
    </div>
  `;
  list.appendChild(form);
  document.getElementById('reply-input-' + postId + '-' + parentId).focus();
}

async function submitComment(postId) {
  const input = document.getElementById('comment-input-' + postId);
  const body = input.value.trim();
  if (!body) return;
  await submitCommentBody(postId, body, null);
  input.value = '';
}

async function submitReply(postId, parentId) {
  const input = document.getElementById('reply-input-' + postId + '-' + parentId);
  const body = input.value.trim();
  if (!body) return;
  await submitCommentBody(postId, body, parentId);
  // Remove reply form
  const form = input.closest('.comment-reply-form');
  if (form) form.remove();
  // Reload comments
  await loadComments(postId);
}

async function submitCommentBody(postId, body, parentId) {
  try {
    const payload = { body };
    if (parentId) payload.parent_id = parentId;
    const res = await fetch('/api/posts/' + postId + '/comments', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
    if (!res.ok) {
      const data = await res.json();
      showToast('❌ ' + (data.error || 'Failed to post comment'));
      return;
    }
    showToast('💬 Comment posted!');
    await loadComments(postId);
    await loadCommentCount(postId);
  } catch (_) {
    showToast('❌ Failed to post comment');
  }
}

function renderMediaView() {
  const feed = $('feed');
  const isPaid = currentUser && (currentUser.paid || currentUser.role === 'admin');

  if (posts.length === 0) {
    feed.innerHTML = `
      <div class="empty-state">
        <div class="empty-icon">📸</div>
        <p>No media yet. Upload something to get started!</p>
      </div>
    `;
    return;
  }

  feed.innerHTML = posts.map(post => {
    const mediaUrl = `/uploads/${post.filename}`;
    const unlocked = post.unlocked !== undefined ? post.unlocked : (!post.locked || isPaid);

    let mediaEl;
    if (post.processing) {
      mediaEl = `<div style="display:flex;align-items:center;justify-content:center;height:100%;background:#111;color:#888;font-size:1.5rem;">⏳</div>`;
    } else if (post.media_type === 'video') {
      mediaEl = `<video src="${mediaUrl}" preload="metadata"></video>`;
    } else {
      const zoom = unlocked
        ? ` role="button" tabindex="0" aria-label="Open image: ${escapeHtml(post.title).replace(/"/g, '&quot;')}" onclick="openLightbox(this.src, this.alt)" onkeydown="if(event.key==='Enter'||event.key===' '){event.preventDefault();openLightbox(this.src,this.alt);}"`
        : '';
      mediaEl = `<img src="${mediaUrl}" alt="${escapeHtml(post.title)}" loading="lazy"${zoom}>`;
    }

    if (!unlocked && !post.processing) {
      mediaEl = `<div class="media-grid-locked"><div class="media-grid-blur">${mediaEl}</div><div class="media-grid-overlay">🔒</div></div>`;
    }

    return `
      <div class="media-grid-item">
        ${mediaEl}
        <div class="media-grid-info">
          <span class="media-grid-title">${escapeHtml(post.title)}</span>
          <span class="media-grid-date">${new Date(post.created_at).toLocaleDateString()}</span>
        </div>
      </div>
    `;
  }).join('');
}

// ── Tab Switching ──

function switchTab(tab) {
  currentTab = tab;
  pagination.offset = 0;
  document.querySelectorAll('.tab').forEach(t => {
    t.classList.toggle('tab-active', t.dataset.tab === tab);
  });
  const feed = $('feed');
  feed.className = 'feed' + (tab === 'media' ? ' feed-media' : '');

  loadContent();
}

// ── Toast ──

function showToast(message, isError) {
  const container = $('toast-container');
  const toast = document.createElement('div');
  toast.className = 'toast';
  toast.innerHTML = `
    <div class="toast-icon">${isError ? '❌' : '✅'}</div>
    <div class="toast-text">${message}</div>
  `;
  container.appendChild(toast);
  setTimeout(() => {
    toast.style.transition = 'opacity 0.5s';
    toast.style.opacity = '0';
    setTimeout(() => toast.remove(), 500);
  }, 4000);
}

// ── Umami Tracking ──

async function initUmamiTracking() {
  try {
    const res = await fetch(API.analytics);
    if (!res.ok) return;
    const settings = await res.json();
    if (!settings.tracking_enabled || !settings.umami_script_url || !settings.umami_website_id) return;

    let src = settings.umami_script_url;
    if (src && !src.match(/\.js$/)) {
      src = src.replace(/\/+$/, '') + '/script.js';
    }
    const script = document.createElement('script');
    script.async = true;
    script.defer = true;
    script.src = src;
    script.setAttribute('data-website-id', settings.umami_website_id);
    document.head.appendChild(script);
  } catch (_) {}
}

// ── Profile + API Tokens (public API only) ──

function openProfileModal() {
  if (!currentUser) { openLoginModal(); return; }
  $('profile-email').textContent = currentUser.email || '';
  const roleBadge = $('profile-role-badge');
  if (currentUser.role === 'admin') {
    roleBadge.textContent = 'Admin';
    roleBadge.style.display = 'inline-flex';
  } else {
    roleBadge.style.display = 'none';
  }
  const paidBadge = $('profile-paid-badge');
  paidBadge.style.display = (currentUser.paid || currentUser.role === 'admin') ? 'inline-flex' : 'none';
  $('token-secret-box').style.display = 'none';
  refreshProfileNotifications();
  loadTokens();
  openModal($('profile-modal'), { onClose: closeProfileModal });
}

function closeProfileModal() {
  closeModal($('profile-modal'));
}

// Backward-compat aliases (old id may be bookmarked)
function openTokensModal() { openProfileModal(); }
function closeTokensModal() { closeProfileModal(); }

async function loadTokens() {
  const listEl = $('token-list');
  try {
    const res = await fetch('/api/tokens');
    if (!res.ok) { listEl.innerHTML = '<p class="auth-subtitle">Could not load tokens.</p>'; return; }
    const tokens = await res.json();
    if (!tokens.length) {
      listEl.innerHTML = '<p class="auth-subtitle">No tokens yet.</p>';
      return;
    }
    listEl.innerHTML = tokens.map(t => {
      const state = t.revoked_at ? '❌ revoked' : (t.expires_at && new Date(t.expires_at) < new Date() ? '⏰ expired' : '✅ active');
      const lastUsed = t.last_used_at ? new Date(t.last_used_at).toLocaleString() : 'never';
      return `<div class="form-group" style="border:1px solid #ddd;border-radius:8px;padding:10px;">
        <strong>${escapeHtml(t.name)}</strong> <small>${state}</small><br>
        <small>created ${new Date(t.created_at).toLocaleString()} · last used ${lastUsed}</small><br>
        ${!t.revoked_at ? `<button type="button" class="auth-switch-link" data-token-action="rotate" data-id="${t.id}">Rotate</button>
        <button type="button" class="auth-switch-link" data-token-action="revoke" data-id="${t.id}">Revoke</button>` : ''}
      </div>`;
    }).join('');
    listEl.querySelectorAll('[data-token-action]').forEach(btn => {
      btn.addEventListener('click', () => handleTokenAction(btn.dataset.tokenAction, btn.dataset.id));
    });
  } catch (_) {
    listEl.innerHTML = '<p class="auth-subtitle">Could not load tokens.</p>';
  }
}

function revealTokenSecret(secret) {
  localStorage.setItem(API_TOKEN_KEY, secret);
  $('token-secret-box').style.display = 'block';
  $('token-secret-value').textContent = secret;
}

async function handleTokenCreate(e) {
  e.preventDefault();
  const name = $('token-name').value.trim();
  if (!name) return;
  try {
    const res = await fetch('/api/tokens', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name }),
    });
    const data = await res.json();
    if (!res.ok) { showToast('❌ ' + (data.error || 'Failed to create token'), true); return; }
    $('token-name').value = '';
    revealTokenSecret(data.token);
    loadTokens();
  } catch (_) {
    showToast('❌ Failed to create token', true);
  }
}

async function handleTokenAction(action, id) {
  const url = action === 'rotate' ? `/api/tokens/${id}/rotate` : `/api/tokens/${id}`;
  try {
    const res = await fetch(url, { method: action === 'rotate' ? 'POST' : 'DELETE' });
    const data = await res.json();
    if (!res.ok) { showToast('❌ ' + (data.error || 'Failed'), true); return; }
    if (action === 'rotate') revealTokenSecret(data.token);
    else showToast('🔑 Token revoked');
    loadTokens();
  } catch (_) {
    showToast('❌ Failed', true);
  }
}

// ── Notifications (in-app, SSE, Web Push) ──
//
// Everything below stays inert unless GET /api/notifications/config reports
// notifications as enabled. Every browser capability (Notification, Push,
// EventSource, service workers) is feature-detected so an older browser just
// keeps the quiet UI instead of throwing.

const NOTIF_STORE_KEY = 'redchef_notifications';
const NOTIF_LIMIT = 20;
const NOTIF_ICON =
  "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 96 96'%3E%3Crect width='96' height='96' rx='24' fill='%23D42B2B'/%3E%3Cpath d='M48 22c-9.4 0-16 7-16 16.4V49l-5.6 9.2c-1 1.6.2 3.6 2 3.6h39.2c1.8 0 3-2 2-3.6L64 49V38.4C64 29 57.4 22 48 22z' fill='%23FFF8F0'/%3E%3Ccircle cx='48' cy='70' r='6' fill='%23FFF8F0'/%3E%3C/svg%3E";

const notif = {
  config: null,
  prefs: null,
  enabled: false,
  initialized: false,
  userId: null,
  items: [],
  stream: null,
  retryTimer: null,
  retryDelay: 3000,
  swReg: null,
  subscribed: false,
  busy: false,
  statusTimer: null,
  prefTimer: null,
  toastTimer: null,
};

function pushSupported() {
  return 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window;
}

function escapeAttr(str) {
  return escapeHtml(String(str == null ? '' : str))
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

// Only same-origin, path-like URLs are allowed through — protects the panel
// from a javascript: or off-site url arriving in a payload.
function safeNotifUrl(url) {
  if (typeof url !== 'string' || !url) return '/';
  if (url.charAt(0) === '/') return url;
  try {
    const u = new URL(url, window.location.origin);
    if (u.origin === window.location.origin) return u.pathname + u.search + u.hash;
  } catch (_) {}
  return '/';
}

function notifTimeAgo(iso) {
  const then = new Date(iso).getTime();
  if (!then || isNaN(then)) return '';
  const secs = Math.max(0, Math.round((Date.now() - then) / 1000));
  if (secs < 45) return 'Just now';
  const mins = Math.round(secs / 60);
  if (mins < 60) return mins + 'm ago';
  const hours = Math.round(mins / 60);
  if (hours < 24) return hours + 'h ago';
  const days = Math.round(hours / 24);
  if (days < 7) return days + 'd ago';
  return new Date(then).toLocaleDateString('en-US', { month: 'short', day: 'numeric' });
}

// ── Local store (recent list, capped) ──

function loadStoredNotifications() {
  try {
    const raw = localStorage.getItem(NOTIF_STORE_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed
      .filter(n => n && typeof n.id === 'string')
      .slice(0, NOTIF_LIMIT)
      .map(n => ({
        id: n.id,
        type: typeof n.type === 'string' ? n.type : 'new_post',
        title: typeof n.title === 'string' ? n.title : '',
        body: typeof n.body === 'string' ? n.body : '',
        url: safeNotifUrl(n.url),
        created_at: typeof n.created_at === 'string' ? n.created_at : '',
        read: !!n.read,
      }));
  } catch (_) {
    return [];
  }
}

function saveStoredNotifications() {
  try {
    localStorage.setItem(NOTIF_STORE_KEY, JSON.stringify(notif.items.slice(0, NOTIF_LIMIT)));
  } catch (_) {
    // Storage full or blocked (private mode) — in-memory list still works.
  }
}

function unreadNotificationCount() {
  return notif.items.filter(n => !n.read).length;
}

// ── Badge / panel / list ──

function updateNotifBadge() {
  const badge = $('notif-badge');
  const btn = $('btn-notifications');
  const count = unreadNotificationCount();
  if (badge) {
    if (!notif.enabled || count === 0) {
      badge.hidden = true;
      badge.textContent = '';
    } else {
      badge.hidden = false;
      badge.textContent = count > 9 ? '9+' : String(count);
    }
  }
  if (btn) {
    btn.setAttribute('aria-label', count > 0 ? 'Notifications, ' + count + ' unread' : 'Notifications');
  }
}

function renderNotifList() {
  const list = $('notif-list');
  if (!list) return;

  const markAll = $('notif-mark-all');
  if (markAll) markAll.setAttribute('aria-disabled', unreadNotificationCount() === 0 ? 'true' : 'false');

  if (!notif.items.length) {
    list.innerHTML =
      '<div class="notif-empty">' +
        '<span class="notif-empty-title">Nothing here yet</span>' +
        '<span class="notif-empty-desc">New posts from the Chef will land here.</span>' +
      '</div>';
    return;
  }

  list.innerHTML = notif.items.map(item => {
    const unread = !item.read;
    return (
      '<a class="notif-item ' + (unread ? 'is-unread' : 'is-read') + '"' +
        ' href="' + escapeAttr(item.url) + '"' +
        ' data-notif-id="' + escapeAttr(item.id) + '">' +
        '<span class="notif-item-dot' + (unread ? '' : ' is-read') + '" aria-hidden="true"></span>' +
        '<span class="notif-item-main">' +
          '<span class="notif-item-title">' + escapeHtml(item.title || 'Nieuwe post') + '</span>' +
          (item.body ? '<span class="notif-item-body">' + escapeHtml(item.body) + '</span>' : '') +
          '<span class="notif-item-time">' + escapeHtml(notifTimeAgo(item.created_at)) + '</span>' +
        '</span>' +
      '</a>'
    );
  }).join('');

  list.querySelectorAll('[data-notif-id]').forEach(el => {
    el.addEventListener('click', () => {
      markNotificationRead(el.dataset.notifId);
      closeNotifPanel();
    });
  });
}

function isNotifPanelOpen() {
  const panel = $('notif-panel');
  return !!panel && !panel.hidden;
}

function openNotifPanel() {
  if (!notif.enabled) return;
  const panel = $('notif-panel');
  const btn = $('btn-notifications');
  if (!panel || !btn) return;
  hideNotifToast();
  renderNotifList();
  panel.hidden = false;
  btn.classList.add('is-open');
  btn.setAttribute('aria-expanded', 'true');
  try { panel.focus({ preventScroll: true }); } catch (_) { panel.focus(); }
}

function closeNotifPanel(opts) {
  const panel = $('notif-panel');
  const btn = $('btn-notifications');
  if (!panel || panel.hidden) return;
  panel.hidden = true;
  if (btn) {
    btn.classList.remove('is-open');
    btn.setAttribute('aria-expanded', 'false');
    if (opts && opts.refocus) btn.focus();
  }
}

function toggleNotifPanel() {
  if (isNotifPanelOpen()) closeNotifPanel();
  else openNotifPanel();
}

function markNotificationRead(id) {
  let changed = false;
  notif.items.forEach(n => {
    if (n.id === id && !n.read) { n.read = true; changed = true; }
  });
  if (!changed) return;
  saveStoredNotifications();
  updateNotifBadge();
  renderNotifList();
}

function markAllNotificationsRead() {
  const btn = $('notif-mark-all');
  if (btn && btn.getAttribute('aria-disabled') === 'true') return;
  if (!notif.items.length) return;
  notif.items.forEach(n => { n.read = true; });
  saveStoredNotifications();
  updateNotifBadge();
  renderNotifList();
  hideNotifToast();
}

// ── Toast ──

function showNotifToast(item) {
  const toast = $('notif-toast');
  if (!toast) return;
  const link = $('notif-toast-link');
  const title = $('notif-toast-title');
  const body = $('notif-toast-body');
  if (title) title.textContent = item.title || 'Nieuwe post';
  if (body) body.textContent = item.body || '';
  if (link) link.href = safeNotifUrl(item.url);
  toast.hidden = false;
  if (notif.toastTimer) clearTimeout(notif.toastTimer);
  notif.toastTimer = setTimeout(hideNotifToast, 6000);
}

function hideNotifToast() {
  if (notif.toastTimer) {
    clearTimeout(notif.toastTimer);
    notif.toastTimer = null;
  }
  const toast = $('notif-toast');
  if (toast) toast.hidden = true;
}

// ── Incoming event ──

function handleIncomingNotification(ev) {
  if (!ev || typeof ev !== 'object') return;
  const id = typeof ev.id === 'string' ? ev.id : '';
  if (!id) return;
  if (notif.items.some(n => n.id === id)) return;

  const panelVisible = isNotifPanelOpen() && !document.hidden;
  const item = {
    id,
    type: typeof ev.type === 'string' ? ev.type : 'new_post',
    title: typeof ev.title === 'string' ? ev.title : 'Nieuwe post',
    body: typeof ev.body === 'string' ? ev.body : '',
    url: safeNotifUrl(ev.url),
    created_at: typeof ev.created_at === 'string' ? ev.created_at : new Date().toISOString(),
    read: panelVisible,
  };

  notif.items.unshift(item);
  if (notif.items.length > NOTIF_LIMIT) notif.items.length = NOTIF_LIMIT;
  saveStoredNotifications();
  updateNotifBadge();
  if (panelVisible) renderNotifList();
  if (!item.read) showNotifToast(item);
  maybeSystemNotification(item);
}

// The tab is hidden: raise a real OS notification through the service worker so
// the event still reaches the user while they are looking at something else.
function maybeSystemNotification(item) {
  if (!document.hidden) return;
  if (!('Notification' in window) || Notification.permission !== 'granted') return;
  const reg = notif.swReg;
  if (!reg || typeof reg.showNotification !== 'function') return;
  try {
    reg.showNotification(item.title || 'Nieuwe post', {
      body: item.body || '',
      icon: NOTIF_ICON,
      badge: NOTIF_ICON,
      tag: item.id,
      data: { url: safeNotifUrl(item.url) },
    });
  } catch (_) {}
}

// ── SSE stream ──

function startNotifStream() {
  if (!notif.enabled || !currentUser) return;
  if (typeof EventSource === 'undefined') return;
  if (notif.stream) return;

  let es;
  try {
    es = new EventSource(API.notifStream);
  } catch (_) {
    return;
  }
  notif.stream = es;

  es.addEventListener('open', () => {
    notif.retryDelay = 3000;
  });

  es.addEventListener('notification', (e) => {
    let ev = null;
    try { ev = JSON.parse(e.data); } catch (_) { return; }
    handleIncomingNotification(ev);
  });

  es.addEventListener('error', () => {
    if (notif.stream !== es) return;
    try { es.close(); } catch (_) {}
    notif.stream = null;
    scheduleNotifReconnect();
  });
}

function scheduleNotifReconnect() {
  if (!notif.enabled || !currentUser) return;
  if (notif.retryTimer) return;
  const delay = notif.retryDelay;
  notif.retryDelay = Math.min(Math.round(notif.retryDelay * 1.7), 15000);
  notif.retryTimer = setTimeout(() => {
    notif.retryTimer = null;
    if (currentUser && notif.enabled) startNotifStream();
  }, delay);
}

function teardownNotifStream() {
  if (notif.stream) {
    try { notif.stream.close(); } catch (_) {}
    notif.stream = null;
  }
  if (notif.retryTimer) {
    clearTimeout(notif.retryTimer);
    notif.retryTimer = null;
  }
  notif.retryDelay = 3000;
}

// ── Config + preferences ──

async function loadNotifConfig() {
  try {
    const res = await fetch(API.notifConfig, { headers: { Accept: 'application/json' } });
    if (!res.ok) return null;
    const cfg = await res.json();
    return cfg && typeof cfg === 'object' ? cfg : null;
  } catch (_) {
    return null;
  }
}

async function loadNotifPrefs() {
  try {
    const res = await fetch(API.notifPrefs, { headers: { Accept: 'application/json' } });
    if (!res.ok) return null;
    const p = await res.json();
    if (!p || typeof p !== 'object') return null;
    notif.prefs = {
      new_posts: p.new_posts !== false,
      email: p.email !== false,
      push: p.push !== false,
    };
    return notif.prefs;
  } catch (_) {
    return null;
  }
}

function prefChecked(id) {
  const el = $(id);
  return !!(el && el.checked);
}

function renderPrefsUI() {
  const prefs = notif.prefs || { new_posts: true, email: true, push: true };
  const map = { 'pref-new-posts': 'new_posts', 'pref-push': 'push', 'pref-email': 'email' };
  Object.keys(map).forEach(id => {
    const el = $(id);
    if (el) el.checked = prefs[map[id]] !== false;
  });
  updateWebPushUI();
}

function setPrefStatus(text, tone) {
  if (notif.statusTimer) {
    clearTimeout(notif.statusTimer);
    notif.statusTimer = null;
  }
  const el = $('pref-status');
  if (!el) return;
  el.textContent = text || '';
  if (tone) el.dataset.tone = tone;
  else delete el.dataset.tone;
}

function flashPrefStatus(text, tone) {
  setPrefStatus(text, tone);
  notif.statusTimer = setTimeout(() => {
    notif.statusTimer = null;
    updateWebPushUI();
  }, 2600);
}

async function saveNotifPrefs() {
  const payload = {
    new_posts: prefChecked('pref-new-posts'),
    email: prefChecked('pref-email'),
    push: prefChecked('pref-push'),
  };
  if (notif.prefs) Object.assign(notif.prefs, payload);
  flashPrefStatus('Saving…', 'pending');

  try {
    const res = await fetch(API.notifPrefs, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
    if (!res.ok) throw new Error('failed');
    let saved = null;
    try { saved = await res.json(); } catch (_) {}
    if (saved && typeof saved === 'object') {
      notif.prefs = {
        new_posts: saved.new_posts !== false,
        email: saved.email !== false,
        push: saved.push !== false,
      };
    }
    flashPrefStatus('Preferences saved.', 'ok');
  } catch (_) {
    flashPrefStatus('Could not save your preferences.', 'error');
  }
}

function scheduleNotifPrefSave() {
  if (notif.prefTimer) clearTimeout(notif.prefTimer);
  notif.prefTimer = setTimeout(() => {
    notif.prefTimer = null;
    saveNotifPrefs();
  }, 250);
}

// ── Web Push ──

function urlBase64ToUint8Array(base64String) {
  const padding = '='.repeat((4 - (base64String.length % 4)) % 4);
  const base64 = (base64String + padding).replace(/-/g, '+').replace(/_/g, '/');
  const raw = atob(base64);
  const output = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) output[i] = raw.charCodeAt(i);
  return output;
}

function bytesEqual(a, b) {
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

function syncWebPushButton() {
  const btn = $('btn-enable-web-push');
  if (!btn) return;
  const cfg = notif.config || {};

  if (!notif.enabled || !pushSupported() ||
      !cfg.web_push_enabled || !cfg.vapid_public_key ||
      Notification.permission === 'denied') {
    btn.hidden = true;
    return;
  }
  btn.hidden = false;
  btn.textContent = notif.subscribed ? 'Disable browser notifications' : 'Enable browser notifications';
}

function updateWebPushUI() {
  const btn = $('btn-enable-web-push');
  const cfg = notif.config || {};

  if (!notif.enabled) {
    if (btn) btn.hidden = true;
    setPrefStatus('');
    return;
  }
  if (!pushSupported()) {
    if (btn) btn.hidden = true;
    setPrefStatus('This browser does not support push notifications.', 'muted');
    return;
  }
  if (!cfg.web_push_enabled || !cfg.vapid_public_key) {
    if (btn) btn.hidden = true;
    setPrefStatus('Push notifications are not set up on this server yet.', 'muted');
    return;
  }
  if (Notification.permission === 'denied') {
    if (btn) btn.hidden = true;
    setPrefStatus('Notifications are blocked for this site. Allow them in your browser settings first.', 'muted');
    return;
  }

  syncWebPushButton();
  setPrefStatus(
    notif.subscribed
      ? 'This browser will show a notification when a new post goes live.'
      : 'Get a browser notification when a new post goes live.',
    'muted'
  );
}

async function refreshPushSubscriptionState() {
  if (!pushSupported() || !notif.swReg) {
    notif.subscribed = false;
    return;
  }
  try {
    const sub = await notif.swReg.pushManager.getSubscription();
    notif.subscribed = !!sub;
  } catch (_) {
    notif.subscribed = false;
  }
}

async function postWebPushSubscription(sub) {
  let json = null;
  try {
    json = typeof sub.toJSON === 'function' ? sub.toJSON() : sub;
  } catch (_) {
    json = sub;
  }
  const endpoint = (json && json.endpoint) || '';
  const keys = (json && json.keys) || {};
  if (!endpoint || !keys.p256dh || !keys.auth) return false;

  try {
    const res = await fetch(API.notifWebPush, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ endpoint, keys: { p256dh: keys.p256dh, auth: keys.auth } }),
    });
    return res.ok;
  } catch (_) {
    return false;
  }
}

async function deleteWebPushSubscription(endpoint) {
  if (!endpoint) return false;
  try {
    const res = await fetch(API.notifWebPush, {
      method: 'DELETE',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ endpoint }),
    });
    return res.ok;
  } catch (_) {
    return false;
  }
}

async function enableWebPush() {
  if (notif.busy) return;
  const btn = $('btn-enable-web-push');
  notif.busy = true;
  if (btn) btn.disabled = true;

  try {
    const permission = await Notification.requestPermission();
    if (permission !== 'granted') {
      setPrefStatus('Notification permission was not granted, so nothing will be sent.', 'error');
      return;
    }

    const reg = notif.swReg || (await navigator.serviceWorker.ready);
    notif.swReg = reg;

    const cfg = notif.config || {};
    const wantKey = cfg.vapid_public_key ? urlBase64ToUint8Array(cfg.vapid_public_key) : null;

    let sub = await reg.pushManager.getSubscription();

    // A subscription created with an older VAPID key cannot be used by this
    // server, so replace it instead of registering a dead endpoint.
    if (sub && wantKey && sub.options && sub.options.applicationServerKey &&
        !bytesEqual(new Uint8Array(sub.options.applicationServerKey), wantKey)) {
      try { await sub.unsubscribe(); } catch (_) {}
      sub = null;
    }

    if (!sub) {
      sub = await reg.pushManager.subscribe({
        userVisibleOnly: true,
        applicationServerKey: wantKey || undefined,
      });
    }

    const ok = await postWebPushSubscription(sub);
    notif.subscribed = ok;
    if (ok) setPrefStatus('Browser notifications are on.', 'ok');
    else setPrefStatus('Subscribed here, but the server did not accept it. Try again later.', 'error');
  } catch (err) {
    const detail = err && err.message ? ' ' + err.message : '';
    setPrefStatus('Could not enable browser notifications.' + detail, 'error');
  } finally {
    notif.busy = false;
    if (btn) btn.disabled = false;
    syncWebPushButton();
  }
}

async function disableWebPush() {
  if (notif.busy) return;
  const btn = $('btn-enable-web-push');
  notif.busy = true;
  if (btn) btn.disabled = true;

  try {
    let sub = null;
    if (notif.swReg) {
      try { sub = await notif.swReg.pushManager.getSubscription(); } catch (_) {}
    }
    const endpoint = sub ? sub.endpoint : '';
    if (sub) {
      try { await sub.unsubscribe(); } catch (_) {}
    }
    if (endpoint) await deleteWebPushSubscription(endpoint);
    notif.subscribed = false;
    setPrefStatus('Browser notifications are off.', 'ok');
  } catch (_) {
    setPrefStatus('Could not turn off browser notifications.', 'error');
  } finally {
    notif.busy = false;
    if (btn) btn.disabled = false;
    syncWebPushButton();
  }
}

function toggleWebPush() {
  if (notif.subscribed) disableWebPush();
  else enableWebPush();
}

// ── Service worker ──

async function registerNotifServiceWorker() {
  if (!('serviceWorker' in navigator)) return;
  try {
    notif.swReg = await navigator.serviceWorker.register('/sw.js');
  } catch (_) {
    notif.swReg = null;
    return;
  }

  await refreshPushSubscriptionState();

  // Re-register an existing subscription: the server may have lost it, or the
  // browser may have refreshed the endpoint since the last visit.
  const cfg = notif.config || {};
  if (notif.subscribed && cfg.web_push_enabled &&
      'Notification' in window && Notification.permission === 'granted') {
    try {
      const sub = await notif.swReg.pushManager.getSubscription();
      if (sub) await postWebPushSubscription(sub);
    } catch (_) {}
  }

  syncWebPushButton();
}

// ── Lifecycle ──

async function initNotifications() {
  if (!currentUser) return;
  // showLoggedIn() also runs after a purchase; only initialise once per user.
  if (notif.initialized && notif.userId === currentUser.id) return;
  notif.userId = currentUser.id;
  notif.initialized = true;

  const cfg = await loadNotifConfig();
  // The user may have signed out while the request was in flight.
  if (!currentUser || notif.userId !== currentUser.id) return;

  notif.config = cfg;
  notif.enabled = !!(cfg && cfg.enabled);

  // A session may have started before the request resolved; only one stream.
  notif.items = loadStoredNotifications();

  if (!notif.enabled) {
    teardownNotifStream();
    const wrapEl = $('notif-wrap');
    if (wrapEl) wrapEl.style.display = 'none';
    const blockEl = $('profile-notif');
    if (blockEl) blockEl.style.display = 'none';
    closeNotifPanel();
    notif.items = [];
    updateNotifBadge();
    return;
  }

  const wrap = $('notif-wrap');
  if (wrap) wrap.style.display = 'flex';

  updateNotifBadge();
  renderNotifList();

  await loadNotifPrefs();
  renderPrefsUI();

  startNotifStream();
  registerNotifServiceWorker();
}

function refreshProfileNotifications() {
  if (!notif.enabled) {
    const block = $('profile-notif');
    if (block) block.style.display = 'none';
    return;
  }
  const block = $('profile-notif');
  if (block) block.style.display = 'block';
  renderPrefsUI();
  refreshPushSubscriptionState().then(syncWebPushButton);
}

function teardownNotifications() {
  teardownNotifStream();
  hideNotifToast();
  closeNotifPanel();

  notif.enabled = false;
  notif.initialized = false;
  notif.userId = null;
  notif.config = null;
  notif.prefs = null;
  notif.items = [];
  notif.subscribed = false;
  notif.busy = false;
  if (notif.prefTimer) { clearTimeout(notif.prefTimer); notif.prefTimer = null; }

  const wrap = $('notif-wrap');
  if (wrap) wrap.style.display = 'none';
  const block = $('profile-notif');
  if (block) block.style.display = 'none';
  const list = $('notif-list');
  if (list) list.innerHTML = '';
  updateNotifBadge();

  // Don't carry one account's notifications into the next session.
  try { localStorage.removeItem(NOTIF_STORE_KEY); } catch (_) {}
}

// ── Init ──

document.addEventListener('DOMContentLoaded', () => {
  initUmamiTracking();

  // Auth
  $('btn-login').addEventListener('click', openLoginModal);
  $('btn-register').addEventListener('click', openRegisterModal);
  $('btn-logout').addEventListener('click', handleLogout);

  // Login modal
  $('login-modal-close').addEventListener('click', closeLoginModal);
  $('login-modal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) closeLoginModal();
  });
  $('login-form').addEventListener('submit', handleLogin);
  $('btn-demo-login').addEventListener('click', useDemoLogin);

  // Register modal
  $('register-modal-close').addEventListener('click', closeRegisterModal);
  $('register-modal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) closeRegisterModal();
  });
  $('register-form').addEventListener('submit', handleRegister);

  // Switch between login/register
  $('switch-to-register').addEventListener('click', () => {
    closeLoginModal();
    openRegisterModal();
  });
  $('switch-to-login').addEventListener('click', () => {
    closeRegisterModal();
    openLoginModal();
  });

  // Forgot / reset password modals
  $('switch-to-forgot').addEventListener('click', openForgotModal);
  $('forgot-modal-close').addEventListener('click', closeForgotModal);
  $('forgot-modal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) closeForgotModal();
  });
  $('forgot-form').addEventListener('submit', handleForgot);
  $('switch-forgot-to-login').addEventListener('click', () => {
    closeForgotModal();
    openLoginModal();
  });
  $('reset-modal-close').addEventListener('click', closeResetModal);
  $('reset-modal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) closeResetModal();
  });
  $('reset-form').addEventListener('submit', handleReset);

  // Open the reset modal when arriving with a reset token
  if (new URLSearchParams(window.location.search).get('token')) {
    openResetModal();
  }

  // Returning to the device approval page after login? Prompt sign-in.
  const nextPath = nextRedirectPath();
  if (nextPath && !currentUser) {
    checkAuth().then(() => {
      if (currentUser) {
        window.location.assign(nextPath);
      } else {
        openLoginModal();
      }
    });
  }

  // Paywall
  $('btn-unlock').addEventListener('click', handleUnlock);

  // Profile (includes API tokens for public API)
  $('btn-profile').addEventListener('click', openProfileModal);
  $('profile-modal-close').addEventListener('click', closeProfileModal);
  $('profile-modal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) closeProfileModal();
  });
  $('token-create-form').addEventListener('submit', handleTokenCreate);
  $('token-copy-btn').addEventListener('click', () => {
    navigator.clipboard.writeText($('token-secret-value').textContent)
      .then(() => showToast('🔑 Token copied'));
  });

  // Notifications (bell, panel, preferences)
  $('btn-notifications').addEventListener('click', (e) => {
    e.stopPropagation();
    toggleNotifPanel();
  });
  $('notif-mark-all').addEventListener('click', markAllNotificationsRead);
  document.addEventListener('click', (e) => {
    if (!isNotifPanelOpen()) return;
    const panel = $('notif-panel');
    const btn = $('btn-notifications');
    if (panel && panel.contains(e.target)) return;
    if (btn && btn.contains(e.target)) return;
    closeNotifPanel();
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && isNotifPanelOpen()) closeNotifPanel({ refocus: true });
  });
  ['pref-new-posts', 'pref-push', 'pref-email'].forEach(id => {
    const el = $(id);
    if (el) el.addEventListener('change', scheduleNotifPrefSave);
  });
  $('btn-enable-web-push').addEventListener('click', toggleWebPush);
  $('notif-toast-close').addEventListener('click', hideNotifToast);
  $('notif-toast-link').addEventListener('click', hideNotifToast);

  // iDEAL modal
  $('ideal-modal-close').addEventListener('click', closeIdealModal);
  $('ideal-modal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) closeIdealModal();
  });
  $('ideal-form').addEventListener('submit', handleIdealSubmit);

  // Filter
  $('btn-filter-apply').addEventListener('click', () => { pagination.offset = 0; loadContent(); });
  // Auto-filter on Enter in date/search fields
  $('filter-date-from').addEventListener('keydown', e => { if (e.key === 'Enter') { pagination.offset = 0; loadContent(); } });
  $('filter-date-to').addEventListener('keydown', e => { if (e.key === 'Enter') { pagination.offset = 0; loadContent(); } });
  $('filter-q').addEventListener('keydown', e => { if (e.key === 'Enter') { pagination.offset = 0; loadContent(); } });
  $('filter-tag').addEventListener('change', () => { pagination.offset = 0; loadContent(); });

  // Pagination
  $('btn-page-prev').addEventListener('click', pagePrev);
  $('btn-page-next').addEventListener('click', pageNext);

  // Tab switching
  document.querySelectorAll('.tab').forEach(tab => {
    tab.addEventListener('click', () => switchTab(tab.dataset.tab));
  });

  // Load
  checkOIDC();
  checkDemoConfig();
  checkAuth().then(loadContent);
});

// ── Lightbox ──

let lightboxEl = null;

function ensureLightbox() {
  if (lightboxEl) return lightboxEl;
  lightboxEl = document.createElement('div');
  lightboxEl.id = 'lightbox';
  lightboxEl.className = 'lightbox';
  lightboxEl.setAttribute('role', 'dialog');
  lightboxEl.setAttribute('aria-modal', 'true');
  lightboxEl.setAttribute('aria-label', 'Image preview');
  lightboxEl.innerHTML = `
    <button type="button" class="lightbox-close" aria-label="Sluiten">✕</button>
    <img src="" alt="">
  `;
  lightboxEl.addEventListener('click', e => {
    if (e.target === lightboxEl) closeLightbox();
  });
  lightboxEl.querySelector('.lightbox-close').addEventListener('click', closeLightbox);
  document.addEventListener('keydown', e => {
    if (lightboxEl.style.display !== 'flex') return;
    if (e.key === 'Escape') closeLightbox();
    else if (e.key === 'Tab') {
      e.preventDefault();
      lightboxEl.querySelector('.lightbox-close').focus();
    }
  });
  document.body.appendChild(lightboxEl);
  return lightboxEl;
}

let lightboxRestoreFocus = null;

function openLightbox(src, alt) {
  const el = ensureLightbox();
  const img = el.querySelector('img');
  img.src = src;
  img.alt = alt || '';
  lightboxRestoreFocus = document.activeElement;
  el.style.display = 'flex';
  document.body.style.overflow = 'hidden';
  el.querySelector('.lightbox-close').focus({ preventScroll: true });
}

function closeLightbox() {
  if (!lightboxEl) return;
  lightboxEl.style.display = 'none';
  document.body.style.overflow = '';
  if (lightboxRestoreFocus && document.contains(lightboxRestoreFocus) && typeof lightboxRestoreFocus.focus === 'function') {
    lightboxRestoreFocus.focus({ preventScroll: true });
  }
  lightboxRestoreFocus = null;
}
