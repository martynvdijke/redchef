import 'dart:convert';

import 'package:dio/dio.dart';
import '../auth/storage.dart';
import 'models.dart';

/// Hosted RedChef instance offered on first run. Users can still point the app
/// at their own self-hosted server from onboarding.
const String defaultRedChefBaseUrl = 'https://redchef.vandijke.xyz';

/// Extracts cookie [name] from a raw `Cookie:` request header value
/// (`a=b; session=xyz`). Used to read the session captured by the OIDC WebView.
///
/// Returns `null` when the cookie is absent or was cleared (empty value), which
/// lets callers treat logout / expiry uniformly.
String? parseCookieHeader(String? header, String name) {
  if (header == null || header.isEmpty) return null;
  for (final part in header.split(';')) {
    final pair = part.trim();
    final equals = pair.indexOf('=');
    if (equals <= 0) continue;
    if (pair.substring(0, equals).trim() != name) continue;
    final value = pair.substring(equals + 1).trim();
    return value.isEmpty ? null : value;
  }
  return null;
}

class ApiClient {
  final Dio dio;
  String? _baseUrl;
  String? _cookie;

  /// Set when [init] failed to read the persisted session from secure storage.
  /// Callers should surface this instead of treating the user as signed out.
  String? secureStorageError;

  ApiClient({Dio? dioInstance})
      : dio = dioInstance ?? Dio(BaseOptions(connectTimeout: const Duration(seconds: 12), receiveTimeout: const Duration(seconds: 12))) {
    dio.interceptors.add(InterceptorsWrapper(
      onRequest: (options, handler) async {
        if (_cookie != null && _cookie!.isNotEmpty) {
          options.headers['Cookie'] = 'session_token=$_cookie';
        }
        handler.next(options);
      },
      onResponse: (response, handler) async {
        _captureCookie(response);
        handler.next(response);
      },
      onError: (e, handler) async {
        if (e.response != null) _captureCookie(e.response!);
        handler.next(e);
      },
    ));
  }

  void _captureCookie(Response r) {
    final setCookie = r.headers.map['set-cookie'] ?? r.headers.map['Set-Cookie'];
    if (setCookie == null) return;
    for (final c in setCookie) {
      final match = RegExp(r'session_token=([^;]+)').firstMatch(c);
      if (match != null) {
        final token = match.group(1)!;
        if (token.isEmpty) {
          _cookie = null;
          try { SecureStore.clearCookie(); } catch (_) {}
        } else {
          _cookie = token;
          try { SecureStore.setCookie(token); } catch (_) {}
        }
      }
    }
  }

  Future<void> init() async {
    try {
      _baseUrl = await SecureStore.getBaseUrl();
      _cookie = await SecureStore.getCookie();
      secureStorageError = null;
    } catch (e) {
      // Do NOT silently fall through as anonymous: a failed read means the
      // session is unknown, not that the user is signed out. Record it so the
      // auth layer can surface an actionable error instead of flipping the UI.
      secureStorageError = e.toString();
    }
    if (_baseUrl != null && _baseUrl!.isNotEmpty) {
      dio.options.baseUrl = _baseUrl!;
    }
  }

  /// Whether a session cookie is currently held in memory (restored from
  /// storage or captured from a prior response).
  bool get hasSessionCookie => _cookie != null && _cookie!.isNotEmpty;

  /// Forgets the session cookie in memory and in secure storage. Used when the
  /// server definitively rejects the session (HTTP 401).
  Future<void> clearSession() async {
    _cookie = null;
    try {
      await SecureStore.clearCookie();
    } catch (_) {}
  }

  String? get baseUrl {
    if (_baseUrl != null && _baseUrl!.isNotEmpty) return _baseUrl;
    final b = dio.options.baseUrl;
    if (b.isNotEmpty) return b;
    return null;
  }

  Future<void> setBaseUrl(String url) async {
    var v = url.trim();
    if (v.endsWith('/')) v = v.substring(0, v.length - 1);
    _baseUrl = v;
    dio.options.baseUrl = v;
    try {
      await SecureStore.setBaseUrl(v);
    } catch (_) {}
  }

  // For tests / direct assignment without secure storage.
  void setBaseUrlSync(String url) {
    var v = url.trim();
    if (v.endsWith('/')) v = v.substring(0, v.length - 1);
    _baseUrl = v;
    dio.options.baseUrl = v;
  }

  /// Exchanges a one-time OIDC handoff code for a normal session. Returns the
  /// session token on success (also persisted for subsequent requests).
  Future<String?> exchangeMobileAuthCode(String code) async {
    final r = await dio.post('/api/auth/mobile/exchange', data: {'code': code});
    final data = r.data;
    if (data is! Map) return null;
    final session = data['session']?.toString();
    if (session == null || session.isEmpty) return null;
    await setSessionCookie(session);
    return session;
  }

  /// Stores a `session_token` value captured from login/OIDC, in memory and
  /// in secure storage, so subsequent requests are authenticated.
  Future<void> setSessionCookie(String value) async {
    _cookie = value;
    try {
      await SecureStore.setCookie(value);
    } catch (_) {}
  }

  /// Fetches public auth configuration. Returns a disabled result when the
  /// server hides/does not offer demo access or cannot be reached.
  Future<({bool enabled, String? email, String? password})> fetchDemoConfig() async {
    try {
      final r = await dio.get('/api/auth/config', options: Options(validateStatus: (_) => true));
      if (r.statusCode != 200 || r.data is! Map) {
        return (enabled: false, email: null, password: null);
      }
      final demo = (r.data as Map)['demo'];
      if (demo is! Map || demo['enabled'] != true) {
        return (enabled: false, email: null, password: null);
      }
      final email = demo['email']?.toString();
      final password = demo['password']?.toString();
      if (email == null || email.isEmpty || password == null || password.isEmpty) {
        return (enabled: false, email: null, password: null);
      }
      return (enabled: true, email: email, password: password);
    } catch (_) {
      return (enabled: false, email: null, password: null);
    }
  }

  /// Downloads the authenticated user's data export as a JSON string.
  Future<String> exportAccount() async {
    final r = await dio.get('/api/me/export', options: Options(responseType: ResponseType.plain));
    final data = r.data;
    if (data is String) return data;
    if (data is Map || data is List) return jsonEncode(data);
    return data?.toString() ?? '';
  }

  /// Public notification configuration. A server without the notifications
  /// feature (404) or an unreachable host reports everything disabled.
  Future<NotificationConfig> getNotificationConfig() async {
    try {
      final r = await dio.get('/api/notifications/config', options: Options(validateStatus: (_) => true));
      if (r.statusCode == 200 && r.data is Map) {
        return NotificationConfig.fromJson((r.data as Map).cast<String, dynamic>());
      }
    } catch (_) {}
    return const NotificationConfig();
  }

  /// The signed-in user's notification preferences; server defaults (all on)
  /// when the endpoint is unavailable.
  Future<NotificationPrefs> getNotificationPrefs() async {
    try {
      final r = await dio.get('/api/notifications/preferences', options: Options(validateStatus: (_) => true));
      if (r.statusCode == 200 && r.data is Map) {
        return NotificationPrefs.fromJson((r.data as Map).cast<String, dynamic>());
      }
    } catch (_) {}
    return const NotificationPrefs();
  }

  /// Persists [prefs] and returns what the server stored.
  Future<NotificationPrefs> updateNotificationPrefs(NotificationPrefs prefs) async {
    final r = await dio.put('/api/notifications/preferences', data: prefs.toJson());
    if (r.data is Map) {
      return NotificationPrefs.fromJson((r.data as Map).cast<String, dynamic>());
    }
    return prefs;
  }

  /// Registers an FCM device token for the signed-in user (upsert per token).
  Future<void> registerDeviceToken(String token, {String platform = 'android'}) async {
    if (token.trim().isEmpty) return;
    await dio.post('/api/notifications/devices', data: {'token': token, 'platform': platform});
  }

  /// Removes an FCM device token, e.g. on logout so the device stops receiving
  /// the previous user's push messages.
  Future<void> unregisterDeviceToken(String token) async {
    if (token.trim().isEmpty) return;
    await dio.delete('/api/notifications/devices', data: {'token': token});
  }

  String resolveMedia(String? mediaUrl) {
    if (mediaUrl == null || mediaUrl.isEmpty) return '';
    if (mediaUrl.startsWith('http')) return mediaUrl;
    final base = baseUrl ?? '';
    if (base.isEmpty) return mediaUrl;
    return '$base$mediaUrl';
  }

  // Helpers that prepend baseUrl automatically via dio baseUrl, but allow absolute.
  Dio get client => dio;
}
