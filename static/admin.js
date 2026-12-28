// RedChef - Admin Client

const API = {
  login: '/api/admin/login',
  logout: '/api/admin/logout',
  posts: '/api/admin/posts',
  upload: '/api/admin/upload',
  users: '/api/admin/users',
  comments: '/api/admin/comments',
  settings: '/api/admin/settings/analytics',
  emailSettings: '/api/admin/settings/email',
  profile: '/api/admin/settings/profile',
  notificationSettings: '/api/admin/settings/notifications',
  notificationTest: '/api/admin/settings/notifications/test',
  notificationVapid: '/api/admin/settings/notifications/vapid',
  setupStatus: '/api/setup/status',
  postsSimple: '/api/admin/posts/simple',
  audit: '/api/admin/audit',
};

// Check existing auth on load
async function checkAuth() {
  try {
    const setupRes = await fetch(API.setupStatus);
    if (setupRes.ok) {
      const status = await setupRes.json();
      if (status.needs_setup) {
        window.location.href = '/setup';
        return;
      }
    }
  } catch (_) {}

  try {
    const res = await fetch(API.posts);
    if (res.ok) {
      showDashboard();
      return;
    }
  } catch (_) {}
  showLogin();
}

// Login
async function handleLogin(e) {
  e.preventDefault();
  const email = document.getElementById('username').value;
  const password = document.getElementById('password').value;
  const error = document.getElementById('login-error');

  try {
    const res = await fetch(API.login, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ email, password }),
    });

    if (!res.ok) {
      const data = await res.json();
      error.textContent = data.error || 'Login failed';
      return;
    }

    showDashboard();
  } catch (err) {
    error.textContent = 'Network error';
  }
}

// Logout
async function handleLogout() {
  await fetch(API.logout, { method: 'POST' });
  showLogin();
}

function showLogin() {
  document.getElementById('login-section').style.display = 'flex';
  document.getElementById('dashboard-section').style.display = 'none';
}

function showDashboard() {
  document.getElementById('login-section').style.display = 'none';
  document.getElementById('dashboard-section').style.display = 'block';
  loadPosts();
  loadUsers();
  loadComments();
  loadSettings();
  loadEmailSettings();
  loadNotificationSettings();
  loadProfile();
  loadAudit();
}

// Upload
// ── Recipe & tags helpers ──

function linesToList(text) {
  return text.split('\n').map(s => s.trim()).filter(s => s.length > 0);
}

// toDatetimeLocal converts an ISO timestamp to the datetime-local input
// format in the browser's local time (empty string when absent).
function toDatetimeLocal(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d)) return '';
  const pad = n => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

// collectRecipe(prefix) reads recipe editor fields ("upload-" or "edit-")
// and returns a RecipeData object (zero fields omitted when empty).
function collectRecipe(prefix) {
  const ingredients = linesToList(document.getElementById(prefix + 'ingredients').value);
  const steps = linesToList(document.getElementById(prefix + 'steps').value);
  const servings = parseInt(document.getElementById(prefix + 'servings').value, 10) || 0;
  const prep = parseInt(document.getElementById(prefix + 'prep').value, 10) || 0;
  const cook = parseInt(document.getElementById(prefix + 'cook').value, 10) || 0;
  return {
    ingredients,
    steps,
    servings,
    prep_minutes: prep,
    cook_minutes: cook,
  };
}

function parseTagsInput(text) {
  return text.split(',').map(s => s.trim()).filter(s => s.length > 0);
}

function handleUpload(e) {
  e.preventDefault();
  const form = e.target;
  const formData = new FormData(form);
  const status = document.getElementById('upload-status');
  const progress = document.getElementById('upload-progress');
  const progressFill = document.getElementById('progress-fill');
  const progressText = document.getElementById('progress-text');
  const uploadBtn = document.getElementById('upload-btn');

  status.textContent = '';
  progress.style.display = 'flex';
  progressFill.style.width = '0%';
  progressText.textContent = 'Starting...';
  uploadBtn.disabled = true;

  const xhr = new XMLHttpRequest();

  xhr.upload.onprogress = function (e) {
    if (e.lengthComputable) {
      const pct = Math.round((e.loaded / e.total) * 100);
      progressFill.style.width = pct + '%';
      progressText.textContent = pct + '%';
    } else {
      progressText.textContent = 'Uploading...';
    }
  };

  xhr.onload = function () {
    uploadBtn.disabled = false;
    if (xhr.status >= 200 && xhr.status < 300) {
      progressFill.style.width = '100%';
      progressText.textContent = '✅ Done!';
      status.textContent = 'Upload accepted! Processing in background.';
      status.style.color = '#4CAF50';
      form.reset();
      setTimeout(() => { progress.style.display = 'none'; }, 1500);
      loadPosts();
    } else {
      progress.style.display = 'none';
      try {
        const data = JSON.parse(xhr.responseText);
        status.textContent = data.error || 'Upload failed';
      } catch (_) {
        status.textContent = 'Upload failed';
      }
      status.style.color = '#D42B2B';
    }
  };

  xhr.onerror = function () {
    uploadBtn.disabled = false;
    progress.style.display = 'none';
    status.textContent = 'Network error';
    status.style.color = '#D42B2B';
  };

  xhr.open('POST', API.upload, true);

  // Lifecycle: visibility + optional schedule
  const statusValue = document.getElementById('upload-status').value;
  if (statusValue) formData.append('status', statusValue);
  const scheduled = document.getElementById('upload-scheduled').value;
  if (scheduled) formData.append('scheduled_at', scheduled);

  // Optional structured metadata
  const tags = parseTagsInput(document.getElementById('upload-tags').value);
  if (tags.length > 0) formData.append('tags', tags.join(','));
  const recipe = collectRecipe('upload-');
  if (recipe.ingredients.length || recipe.steps.length || recipe.servings ||
      recipe.prep_minutes || recipe.cook_minutes) {
    formData.append('recipe', JSON.stringify(recipe));
  }

  xhr.send(formData);
}

// ── Lifecycle helpers ──

function postStatusBadge(post) {
  if (post.status === 'draft') {
    return ' <span class="type-badge" style="background:#5a4a2a;color:#ffd479;">📝 Draft</span>';
  }
  if (post.scheduled_at && new Date(post.scheduled_at) > new Date()) {
    const when = new Date(post.scheduled_at).toLocaleString();
    return ` <span class="type-badge" style="background:#1f3a5a;color:#8ec5ff;">⏰ ${when}</span>`;
  }
  return '';
}

function exportBackup() {
  showToast('⏳ Preparing backup...');
  window.location.href = '/api/admin/export';
}

// Load posts
let allPosts = [];

async function loadPosts() {
  const tbody = document.getElementById('posts-table-body');
  tbody.innerHTML = '<tr><td colspan="6" style="text-align:center;padding:2rem;color:#888;">Loading...</td></tr>';

  try {
    const res = await fetch(API.posts);
    if (!res.ok) throw new Error('Failed');
    const posts = await res.json();
    allPosts = posts;

    if (posts.length === 0) {
      tbody.innerHTML = '<tr><td colspan="6" style="text-align:center;padding:2rem;color:#888;">No posts yet. Upload something!</td></tr>';
      return;
    }

    tbody.innerHTML = posts.map(post => {
      const thumbnail = post.thumbnail || post.filename;
      return `
      <tr>
        <td>
          ${post.media_type === 'video'
            ? `<video src="/uploads/${thumbnail}" style="width:80px;height:50px;object-fit:cover;border-radius:4px;" preload="metadata"></video>`
            : `<img src="/uploads/${thumbnail}" style="width:80px;height:50px;object-fit:cover;border-radius:4px;" loading="lazy">`
          }
          ${post.processing ? '<span style="font-size:0.7rem;color:var(--gold);display:block;">⏳ processing</span>' : ''}
        </td>
        <td>
          ${escapeHtml(post.title)}
          ${postStatusBadge(post)}
        </td>
        <td><span class="type-badge type-${post.media_type}">${post.media_type}</span></td>
        <td>
          <span class="lock-status">${post.locked ? '🔒' : '🔓'}</span>
          <button class="lock-btn" onclick="toggleLock(${post.id}, ${post.locked})">
            ${post.locked ? 'Unlock' : 'Lock'}
          </button>
        </td>
        <td>${new Date(post.created_at).toLocaleDateString()}</td>
        <td>
          <button class="lock-btn" onclick="openEditModal(${post.id})">✏️ Edit</button>
          <button class="lock-btn" onclick="openLinksModal(${post.id})">🔗 Links</button>
          <button class="delete-btn" onclick="deletePost(${post.id})">Delete</button>
        </td>
      </tr>
    `}).join('');
  } catch (err) {
    tbody.innerHTML = '<tr><td colspan="6" style="text-align:center;padding:2rem;color:#D42B2B;">Failed to load posts</td></tr>';
  }
}

// Toggle lock state
async function toggleLock(id, currentlyLocked) {
  const newLocked = !currentlyLocked;
  try {
    const res = await fetch(`${API.posts}/${id}`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ locked: newLocked }),
    });
    if (!res.ok) throw new Error('Failed');
    loadPosts();
  } catch (err) {
    alert('Failed to update lock state');
  }
}

// Delete post
async function deletePost(id) {
  if (!confirm('Delete this post? This cannot be undone.')) return;

  try {
    const res = await fetch(`${API.posts}/${id}`, { method: 'DELETE' });
    if (!res.ok) throw new Error('Failed');
    loadPosts();
  } catch (err) {
    alert('Failed to delete post');
  }
}

// ── Edit Post ──

let currentEditPostId = null;

function openEditModal(postId) {
  const post = allPosts.find(p => p.id === postId);
  if (!post) return;
  currentEditPostId = postId;
  document.getElementById('edit-title').value = post.title || '';
  document.getElementById('edit-description').value = post.description || '';

  // Recipe + tags editor
  const recipe = post.recipe || {};
  document.getElementById('edit-ingredients').value = (recipe.ingredients || []).join('\n');
  document.getElementById('edit-steps').value = (recipe.steps || []).join('\n');
  document.getElementById('edit-servings').value = recipe.servings || 0;
  document.getElementById('edit-prep').value = recipe.prep_minutes || 0;
  document.getElementById('edit-cook').value = recipe.cook_minutes || 0;
  document.getElementById('edit-tags').value = (post.tags || []).join(', ');
  document.getElementById('edit-status').value = post.status === 'draft' ? 'draft' : 'published';
  document.getElementById('edit-scheduled').value = toDatetimeLocal(post.scheduled_at);

  // Show the current media and reset the replace-media state.
  const src = post.thumbnail || post.filename;
  document.getElementById('edit-media-preview').innerHTML = src
    ? `<img src="/uploads/${src}" alt="Current media" style="max-width:100%;max-height:130px;border-radius:4px;object-fit:cover;">`
    : '<span style="color:#888;font-size:13px;">No media</span>';
  document.getElementById('edit-media-file').value = '';
  document.getElementById('replace-media-status').textContent = '';
  document.getElementById('replace-media-btn').disabled = false;

  document.getElementById('edit-modal').style.display = 'flex';
}

function closeEditModal() {
  document.getElementById('edit-modal').style.display = 'none';
  currentEditPostId = null;
}

// Replace the media file of the post being edited. Keeps the post's ID,
// title, description and lock state; only the photo/video is swapped.
async function replaceMedia() {
  if (!currentEditPostId) return;

  const fileInput = document.getElementById('edit-media-file');
  const file = fileInput.files[0];
  if (!file) {
    showToast('❌ Choose a file first');
    return;
  }

  const btn = document.getElementById('replace-media-btn');
  const statusEl = document.getElementById('replace-media-status');
  btn.disabled = true;
  statusEl.textContent = '⏳ Uploading and processing...';

  const formData = new FormData();
  formData.append('file', file);

  try {
    const res = await fetch(`${API.posts}/${currentEditPostId}/media`, {
      method: 'PUT',
      body: formData,
    });
    const data = await res.json();
    if (!res.ok) {
      showToast('❌ ' + (data.error || 'Failed to replace media'));
      statusEl.textContent = '';
      return;
    }
    showToast('✅ Media replaced');
    statusEl.textContent = '✅ Media replaced';
    await loadPosts();
    const post = allPosts.find(p => p.id === currentEditPostId);
    if (post) {
      const src = post.thumbnail || post.filename;
      document.getElementById('edit-media-preview').innerHTML = src
        ? `<img src="/uploads/${src}?v=${Date.now()}" alt="Current media" style="max-width:100%;max-height:130px;border-radius:4px;object-fit:cover;">`
        : '<span style="color:#888;font-size:13px;">No media</span>';
    }
  } catch (_) {
    showToast('❌ Failed to replace media');
    statusEl.textContent = '';
  } finally {
    btn.disabled = false;
  }
}

async function handleEditSubmit(e) {
  e.preventDefault();
  if (!currentEditPostId) return;

  const title = document.getElementById('edit-title').value.trim();
  const description = document.getElementById('edit-description').value;
  if (!title) return;

  try {
    const body = { title, description };
    body.recipe = collectRecipe('edit-');
    body.tags = parseTagsInput(document.getElementById('edit-tags').value);

    // Lifecycle: status + schedule. Empty schedule clears any existing one.
    const editPost = allPosts.find(p => p.id === currentEditPostId);
    body.status = document.getElementById('edit-status').value;
    const schedVal = document.getElementById('edit-scheduled').value;
    if (schedVal) {
      // datetime-local is browser-local; convert to UTC RFC3339 for the API.
      body.scheduled_at = new Date(schedVal).toISOString();
    } else if (editPost && editPost.scheduled_at) {
      body.clear_schedule = true;
    }

    const res = await fetch(`${API.posts}/${currentEditPostId}`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
    if (!res.ok) {
      const data = await res.json();
      showToast('❌ ' + (data.error || 'Failed to update post'));
      return;
    }
    showToast('✅ Post updated');
    closeEditModal();
    loadPosts();
  } catch (_) {
    showToast('❌ Failed to update post');
  }
}

// ── Comments Management ──

async function loadComments() {
  const tbody = document.getElementById('comments-table-body');
  tbody.innerHTML = '<tr><td colspan="5" style="text-align:center;padding:2rem;color:#888;">Loading...</td></tr>';

  try {
    const res = await fetch(API.comments);
    if (!res.ok) throw new Error('Failed');
    const comments = await res.json();

    if (comments.length === 0) {
      tbody.innerHTML = '<tr><td colspan="5" style="text-align:center;padding:2rem;color:#888;">No comments yet.</td></tr>';
      return;
    }

    tbody.innerHTML = comments.map(c => `
      <tr>
        <td title="Post #${c.post_id}">${escapeHtml(c.post_title || ('Post #' + c.post_id))}</td>
        <td>${escapeHtml(c.username || 'User')}</td>
        <td style="max-width:320px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;" title="${escapeHtml(c.body)}">${escapeHtml(c.body)}</td>
        <td>${new Date(c.created_at).toLocaleDateString()}</td>
        <td>
          <button class="delete-btn" onclick="deleteComment(${c.id})">Delete</button>
        </td>
      </tr>
    `).join('');
  } catch (err) {
    tbody.innerHTML = '<tr><td colspan="5" style="text-align:center;padding:2rem;color:#D42B2B;">Failed to load comments</td></tr>';
  }
}

async function deleteComment(id) {
  if (!confirm('Delete this comment?')) return;

  try {
    const res = await fetch(`${API.comments}/${id}`, { method: 'DELETE' });
    if (!res.ok) throw new Error('Failed');
    showToast('🗑️ Comment deleted');
    loadComments();
  } catch (err) {
    showToast('❌ Failed to delete comment');
  }
}

// ── Users Management ──

async function loadUsers() {
  const tbody = document.getElementById('users-table-body');
  tbody.innerHTML = '<tr><td colspan="5" style="text-align:center;padding:2rem;color:#888;">Loading...</td></tr>';

  try {
    const res = await fetch(API.users);
    if (!res.ok) throw new Error('Failed');
    const users = await res.json();

    if (users.length === 0) {
      tbody.innerHTML = '<tr><td colspan="5" style="text-align:center;padding:2rem;color:#888;">No users</td></tr>';
      return;
    }

    tbody.innerHTML = users.map(user => `
      <tr>
        <td>${escapeHtml(user.email)}</td>
        <td><span class="type-badge ${user.role === 'admin' ? 'type-photo' : 'type-video'}">${user.role}</span></td>
        <td>
          <span class="lock-status">${user.paid ? '✅ Paid' : '❌ Not Paid'}</span>
          <button class="lock-btn" onclick="togglePaid(${user.id}, ${user.paid})">
            ${user.paid ? 'Revoke' : 'Grant'}
          </button>
        </td>
        <td>${new Date(user.created_at).toLocaleDateString()}</td>
        <td>
          ${user.role === 'admin'
            ? `<button class="lock-btn" onclick="toggleRole(${user.id}, 'normal')">Demote</button>`
            : `<button class="lock-btn" onclick="toggleRole(${user.id}, 'admin')">Promote</button>`
          }
          ${user.role !== 'admin'
            ? `<button class="delete-btn" onclick="deleteUser(${user.id})">Delete</button>`
            : ''
          }
        </td>
      </tr>
    `).join('');
  } catch (err) {
    tbody.innerHTML = '<tr><td colspan="5" style="text-align:center;padding:2rem;color:#D42B2B;">Failed to load users</td></tr>';
  }
}

async function togglePaid(id, currentlyPaid) {
  try {
    const res = await fetch(`${API.users}/${id}`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ paid: !currentlyPaid }),
    });
    if (!res.ok) throw new Error('Failed');
    loadUsers();
  } catch (err) {
    alert('Failed to update user');
  }
}

async function toggleRole(id, newRole) {
  const action = newRole === 'admin' ? 'promote' : 'demote';
  if (!confirm(`${action} this user to ${newRole}?`)) return;
  try {
    const res = await fetch(`${API.users}/${id}`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ role: newRole }),
    });
    if (!res.ok) {
      const data = await res.json();
      alert(data.error || `Failed to ${action} user`);
      return;
    }
    loadUsers();
  } catch (err) {
    alert(`Failed to ${action} user`);
  }
}

async function deleteUser(id) {
  if (!confirm('Delete this user? This cannot be undone.')) return;

  try {
    const res = await fetch(`${API.users}/${id}`, { method: 'DELETE' });
    if (!res.ok) {
      const data = await res.json();
      alert(data.error || 'Failed to delete user');
      return;
    }
    loadUsers();
  } catch (err) {
    alert('Failed to delete user');
  }
}

// Settings
async function loadSettings() {
  try {
    const res = await fetch(API.settings);
    if (!res.ok) return;
    const settings = await res.json();
    document.getElementById('umami-script-url').value = settings.umami_script_url || '';
    document.getElementById('umami-website-id').value = settings.umami_website_id || '';
    document.getElementById('tracking-enabled').checked = settings.tracking_enabled || false;
  } catch (_) {}
}

async function handleSaveSettings(e) {
  e.preventDefault();
  const status = document.getElementById('settings-status');
  status.textContent = 'Saving...';
  status.style.color = '#F5C518';

  try {
    const res = await fetch(API.settings, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        umami_script_url: document.getElementById('umami-script-url').value,
        umami_website_id: document.getElementById('umami-website-id').value,
        tracking_enabled: document.getElementById('tracking-enabled').checked,
      }),
    });

    if (!res.ok) {
      const data = await res.json();
      status.textContent = data.error || 'Failed to save settings';
      status.style.color = '#D42B2B';
      return;
    }

    status.textContent = 'Settings saved';
    status.style.color = '#4CAF50';
  } catch (err) {
    status.textContent = 'Network error';
    status.style.color = '#D42B2B';
  }
}

// Email Settings
async function loadEmailSettings() {
  try {
    const res = await fetch(API.emailSettings);
    if (!res.ok) return;
    const s = await res.json();
    document.getElementById('smtp-host').value = s.smtp_host || '';
    document.getElementById('smtp-port').value = s.smtp_port || 587;
    document.getElementById('smtp-username').value = s.username || '';
    document.getElementById('smtp-password').value = s.password || '';
    document.getElementById('smtp-from').value = s.from_addr || '';
    document.getElementById('smtp-encryption').value = s.encryption || 'tls';
    document.getElementById('gotify-url').value = s.gotify_url || '';
    document.getElementById('gotify-token').value = s.gotify_token || '';
  } catch (_) {}
}

async function handleSaveEmailSettings(e) {
  e.preventDefault();
  const status = document.getElementById('email-settings-status');
  status.textContent = 'Saving...';
  status.style.color = '#F5C518';

  try {
    const res = await fetch(API.emailSettings, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        smtp_host: document.getElementById('smtp-host').value,
        smtp_port: parseInt(document.getElementById('smtp-port').value) || 587,
        username: document.getElementById('smtp-username').value,
        password: document.getElementById('smtp-password').value,
        from_addr: document.getElementById('smtp-from').value,
        encryption: document.getElementById('smtp-encryption').value,
        gotify_url: document.getElementById('gotify-url').value,
        gotify_token: document.getElementById('gotify-token').value,
      }),
    });

    if (!res.ok) {
      const data = await res.json();
      status.textContent = data.error || 'Failed to save email settings';
      status.style.color = '#D42B2B';
      return;
    }

    status.textContent = 'Email settings saved';
    status.style.color = '#4CAF50';
  } catch (err) {
    status.textContent = 'Network error';
    status.style.color = '#D42B2B';
  }
}

// Umami tracking init
async function initUmamiTracking() {
  try {
    const res = await fetch('/api/settings/analytics');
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

// ── Test Email ──

async function handleTestEmail() {
  const status = document.getElementById('email-settings-status');
  status.textContent = 'Sending test email...';
  status.style.color = '#F5C518';

  try {
    const res = await fetch('/api/admin/email/test', { method: 'POST' });
    if (!res.ok) {
      const data = await res.json();
      status.textContent = data.error || 'Test email failed';
      status.style.color = '#D42B2B';
      return;
    }
    const data = await res.json();
    status.textContent = '✅ Test email sent to ' + data.email + ' (and Gotify if configured)';
    status.style.color = '#4CAF50';
  } catch (err) {
    status.textContent = 'Network error';
    status.style.color = '#D42B2B';
  }
}

// ── Notification Settings ──

function setNotificationsStatus(message, color) {
  const status = document.getElementById('notifications-status');
  if (!status) return;
  status.textContent = message || '';
  status.style.color = color || '#888';
}

function setChecked(id, value) {
  const el = document.getElementById(id);
  if (el) el.checked = !!value;
}

function setValue(id, value) {
  const el = document.getElementById(id);
  if (el) el.value = value == null ? '' : value;
}

async function loadNotificationSettings() {
  try {
    const res = await fetch(API.notificationSettings);
    if (!res.ok) return;
    const s = await res.json();

    // Booleans: the master switches default to on (the database default),
    // Web Push and FCM default to off.
    setChecked('notif-enabled', s.enabled !== false);
    setChecked('notif-new-post-enabled', s.new_post_enabled !== false);
    setChecked('notif-web-push-enabled', s.web_push_enabled === true);
    setChecked('notif-fcm-enabled', s.fcm_enabled === true);

    setValue('notif-vapid-subject', s.vapid_subject);
    setValue('notif-vapid-public', s.vapid_public_key);
    setValue('notif-vapid-private', s.vapid_private_key);
    setValue('notif-fcm-project-id', s.fcm_project_id);
    setValue('notif-fcm-client-email', s.fcm_client_email);
    setValue('notif-fcm-private-key', s.fcm_private_key);
  } catch (_) {
    setNotificationsStatus('Could not load notification settings.', '#D42B2B');
  }
}

async function handleSaveNotificationSettings(e) {
  e.preventDefault();
  setNotificationsStatus('Saving…', '#F5C518');

  try {
    const res = await fetch(API.notificationSettings, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        enabled: document.getElementById('notif-enabled').checked,
        new_post_enabled: document.getElementById('notif-new-post-enabled').checked,
        web_push_enabled: document.getElementById('notif-web-push-enabled').checked,
        fcm_enabled: document.getElementById('notif-fcm-enabled').checked,
        vapid_subject: document.getElementById('notif-vapid-subject').value.trim(),
        vapid_public_key: document.getElementById('notif-vapid-public').value.trim(),
        vapid_private_key: document.getElementById('notif-vapid-private').value.trim(),
        fcm_project_id: document.getElementById('notif-fcm-project-id').value.trim(),
        fcm_client_email: document.getElementById('notif-fcm-client-email').value.trim(),
        fcm_private_key: document.getElementById('notif-fcm-private-key').value.trim(),
      }),
    });

    if (!res.ok) {
      const data = await res.json().catch(() => ({}));
      setNotificationsStatus(data.error || 'Failed to save notification settings.', '#D42B2B');
      return;
    }

    setNotificationsStatus('Notification settings saved.', '#4CAF50');
  } catch (_) {
    setNotificationsStatus('Network error', '#D42B2B');
  }
}

async function handleTestNotification() {
  setNotificationsStatus('Sending test notification…', '#F5C518');

  try {
    const res = await fetch(API.notificationTest, { method: 'POST' });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      setNotificationsStatus(data.error || 'Test notification failed.', '#D42B2B');
      return;
    }
    const realtime = data.realtime || 0;
    const webPush = data.web_push || 0;
    const android = data.android || 0;
    const parts = [
      'realtime: ' + realtime,
      'web push: ' + webPush,
      'android: ' + android,
    ];
    setNotificationsStatus('Test sent — ' + parts.join(' · '), '#4CAF50');

    if (realtime === 0 && webPush === 0 && android === 0) {
      setNotificationsStatus(
        'Test sent, but nothing was delivered. Check that a browser subscription or Android device exists, and that the channels are enabled.',
        '#F5C518'
      );
    }
  } catch (_) {
    setNotificationsStatus('Network error', '#D42B2B');
  }
}

async function handleGenerateVapid() {
  if (!confirm('Generate a new VAPID keypair? Existing browser subscriptions will stop working until users re-enable notifications.')) {
    return;
  }
  setNotificationsStatus('Generating VAPID keys…', '#F5C518');

  try {
    const res = await fetch(API.notificationVapid, { method: 'POST' });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      setNotificationsStatus(data.error || 'Could not generate VAPID keys.', '#D42B2B');
      return;
    }
    setValue('notif-vapid-public', data.vapid_public_key);
    setValue('notif-vapid-private', data.vapid_private_key);
    setChecked('notif-web-push-enabled', true);
    setNotificationsStatus('New VAPID keys generated and saved. Review the subject, then save.', '#4CAF50');
  } catch (_) {
    setNotificationsStatus('Network error', '#D42B2B');
  }
}

// Fill the FCM fields from a pasted Firebase service account JSON blob.
function handlePasteServiceAccount() {
  const raw = prompt('Paste the Firebase service account JSON:');
  if (raw === null) return;
  if (!raw.trim()) return;

  let data;
  try {
    data = JSON.parse(raw);
  } catch (_) {
    setNotificationsStatus('That does not look like valid JSON.', '#D42B2B');
    return;
  }

  const projectId = data.project_id || '';
  const clientEmail = data.client_email || '';
  const privateKey = data.private_key || '';

  if (!clientEmail || !privateKey) {
    setNotificationsStatus('The JSON is missing client_email or private_key.', '#D42B2B');
    return;
  }

  setValue('notif-fcm-project-id', projectId);
  setValue('notif-fcm-client-email', clientEmail);
  setValue('notif-fcm-private-key', privateKey);
  setChecked('notif-fcm-enabled', true);

  setNotificationsStatus(
    'Service account loaded. The private key is stored as-is; the server accepts both real newlines and literal \\n. Save to apply.',
    '#4CAF50'
  );
}

// ── Linked Posts Management ──

let currentLinksPostId = null;
let allPostsForLinks = [];

async function openLinksModal(postId) {
  currentLinksPostId = postId;
  const modal = document.getElementById('links-modal');
  modal.style.display = 'flex';

  // Load all posts for the picker
  try {
    const res = await fetch(API.postsSimple);
    if (!res.ok) throw new Error('Failed');
    allPostsForLinks = await res.json();
  } catch (_) {
    allPostsForLinks = [];
  }

  // Load existing links for this post
  let linkedIds = [];
  try {
    const res = await fetch('/api/posts/' + postId);
    if (res.ok) {
      const post = await res.json();
      if (post.linked_posts) {
        linkedIds = post.linked_posts.map(lp => lp.linked_post_id);
      }
    }
  } catch (_) {}

  const list = document.getElementById('links-list');
  list.innerHTML = allPostsForLinks
    .filter(p => p.id !== postId)
    .map(p => {
      const checked = linkedIds.includes(p.id) ? 'checked' : '';
      return `
        <label class="links-item">
          <input type="checkbox" value="${p.id}" ${checked}>
          <span>${escapeHtml(p.title)} (ID: ${p.id})</span>
        </label>
      `;
    }).join('') || '<p style="color:#888;">No other posts available.</p>';
}

function closeLinksModal() {
  document.getElementById('links-modal').style.display = 'none';
  currentLinksPostId = null;
}

async function saveLinks() {
  if (!currentLinksPostId) return;
  const checkboxes = document.querySelectorAll('#links-list input[type="checkbox"]:checked');
  const linkedIds = Array.from(checkboxes).map(cb => parseInt(cb.value));

  try {
    const res = await fetch('/api/admin/posts/' + currentLinksPostId + '/links', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ linked_ids: linkedIds }),
    });
    if (!res.ok) throw new Error('Failed');
    showToast('🔗 Links saved');
    closeLinksModal();
    loadPosts();
  } catch (_) {
    showToast('❌ Failed to save links');
  }
}

function showToast(msg) {
  const el = document.getElementById('toast-admin') || (() => {
    const t = document.createElement('div');
    t.id = 'toast-admin';
    t.style.cssText = 'position:fixed;bottom:20px;right:20px;background:rgba(0,0,0,0.85);color:#fff;padding:12px 20px;border-radius:8px;font-size:0.9rem;z-index:9999;transition:opacity 0.3s;';
    document.body.appendChild(t);
    return t;
  })();
  el.textContent = msg;
  el.style.opacity = '1';
  setTimeout(() => { el.style.opacity = '0'; }, 3000);
}

// Helpers
function escapeHtml(str) {
  const div = document.createElement('div');
  div.textContent = str;
  return div.innerHTML;
}

// ── Admin Profile ──

async function loadProfile() {
  try {
    const res = await fetch(API.profile);
    if (!res.ok) return;
    const p = await res.json();
    document.getElementById('profile-username').value = p.username || '';
    document.getElementById('profile-email').value = p.email || '';
  } catch (_) {}
}

async function handleSaveProfile(e) {
  e.preventDefault();
  const status = document.getElementById('profile-status');
  const email = document.getElementById('profile-email').value.trim();
  status.textContent = 'Saving...';
  status.style.color = '#F5C518';

  if (!email || !email.includes('@')) {
    status.textContent = 'Please enter a valid email address';
    status.style.color = '#D42B2B';
    return;
  }

  try {
    const res = await fetch(API.profile, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ email }),
    });
    if (!res.ok) {
      const data = await res.json();
      status.textContent = data.error || 'Failed to save';
      status.style.color = '#D42B2B';
      return;
    }
    status.textContent = '✅ Email saved';
    status.style.color = '#4CAF50';
    loadProfile();
  } catch (_) {
    status.textContent = 'Network error';
    status.style.color = '#D42B2B';
  }
}

// ── Audit Log ──

async function loadAudit() {
  const tbody = document.getElementById('audit-table-body');
  if (!tbody) return;
  const countEl = document.getElementById('audit-count');
  const params = new URLSearchParams();
  const add = (id, key) => {
    const el = document.getElementById(id);
    if (el && el.value.trim()) params.set(key, el.value.trim());
  };
  add('audit-actor', 'actor');
  add('audit-action', 'action');
  add('audit-entity-type', 'entity_type');
  add('audit-ip', 'ip');
  add('audit-status', 'status');
  add('audit-from', 'from');
  add('audit-to', 'to');
  params.set('limit', '100');

  tbody.innerHTML = '<tr><td colspan="8" style="text-align:center;padding:2rem;color:#888;">Loading...</td></tr>';
  try {
    const res = await fetch(API.audit + '?' + params.toString());
    if (!res.ok) throw new Error('Failed');
    const data = await res.json();
    const entries = data.entries || [];
    if (countEl) countEl.textContent = entries.length + ' of ' + (data.total || 0) + ' entries';
    if (entries.length === 0) {
      tbody.innerHTML = '<tr><td colspan="8" style="text-align:center;padding:2rem;color:#888;">No audit entries match these filters.</td></tr>';
      return;
    }
    tbody.innerHTML = entries.map(e => {
      const when = e.created_at ? new Date(e.created_at).toLocaleString() : '';
      const actor = (e.actor_username || e.actor_id || e.actor_type || '') + (e.actor_role ? ' [' + e.actor_role + ']' : '');
      const entity = (e.entity_type || '') + (e.entity_id ? ' #' + e.entity_id : '');
      const details = e.metadata ? JSON.stringify(e.metadata) : '';
      const outcomeColor = e.outcome === 'success' ? '#4CAF50' : (e.outcome === 'denied' ? '#F5C518' : '#D42B2B');
      return '<tr>' +
        '<td style="white-space:nowrap;">' + escapeHtml(when) + '</td>' +
        '<td>' + escapeHtml(actor) + '</td>' +
        '<td>' + escapeHtml(e.ip || '') + '</td>' +
        '<td><code>' + escapeHtml(e.action || '') + '</code></td>' +
        '<td>' + escapeHtml(entity) + '</td>' +
        '<td>' + escapeHtml(e.summary || '') + '</td>' +
        '<td style="color:' + outcomeColor + ';">' + escapeHtml(e.outcome || '') + '</td>' +
        '<td><small>' + escapeHtml(details) + '</small></td>' +
        '</tr>';
    }).join('');
  } catch (_) {
    tbody.innerHTML = '<tr><td colspan="8" style="text-align:center;padding:2rem;color:#D42B2B;">Failed to load audit log</td></tr>';
  }
}

// ── Theme Toggle ──

function initTheme() {
  const btn = document.getElementById('theme-toggle');
  const saved = localStorage.getItem('admin-theme');
  if (saved === 'light') {
    document.body.classList.add('light-mode');
    btn.textContent = '☀️';
  }

  btn.addEventListener('click', () => {
    const isLight = document.body.classList.toggle('light-mode');
    btn.textContent = isLight ? '☀️' : '🌙';
    localStorage.setItem('admin-theme', isLight ? 'light' : 'dark');
  });
}

// Init
document.addEventListener('DOMContentLoaded', () => {
  document.getElementById('login-form').addEventListener('submit', handleLogin);
  document.getElementById('upload-form').addEventListener('submit', handleUpload);
  document.getElementById('settings-form').addEventListener('submit', handleSaveSettings);
  document.getElementById('email-settings-form').addEventListener('submit', handleSaveEmailSettings);
  document.getElementById('profile-form').addEventListener('submit', handleSaveProfile);
  document.getElementById('btn-test-email').addEventListener('click', handleTestEmail);
  document.getElementById('notifications-form').addEventListener('submit', handleSaveNotificationSettings);
  document.getElementById('btn-test-notification').addEventListener('click', handleTestNotification);
  document.getElementById('btn-generate-vapid').addEventListener('click', handleGenerateVapid);
  document.getElementById('btn-paste-service-account').addEventListener('click', handlePasteServiceAccount);
  document.getElementById('edit-form').addEventListener('submit', handleEditSubmit);
  document.getElementById('logout-btn').addEventListener('click', handleLogout);
  const auditForm = document.getElementById('audit-filter-form');
  if (auditForm) auditForm.addEventListener('submit', (e) => { e.preventDefault(); loadAudit(); });
  initTheme();
  initUmamiTracking();
  checkAuth();
});
