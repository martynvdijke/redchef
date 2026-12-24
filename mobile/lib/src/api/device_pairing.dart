import 'package:dio/dio.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../auth/auth_provider.dart';

/// Characters used by device pairing user codes (excludes I, O, 0 and 1).
const String devicePairingAlphabet = 'ABCDEFGHJKLMNPQRSTUVWXYZ23456789';
const int devicePairingCodeLength = 6;

/// Normalizes a user-entered pairing code: uppercase, without spaces, dashes
/// or underscores. Returns an empty string when invalid characters remain or
/// the code is not exactly six characters.
String normalizeDevicePairingCode(String raw) {
  final buf = StringBuffer();
  for (final rune in raw.toUpperCase().runes) {
    final ch = String.fromCharCode(rune);
    if (ch.trim().isEmpty || ch == '-' || ch == '_') continue;
    buf.write(ch);
  }
  final code = buf.toString();
  if (code.length != devicePairingCodeLength) return '';
  for (final rune in code.runes) {
    if (!devicePairingAlphabet.contains(String.fromCharCode(rune))) return '';
  }
  return code;
}

/// Formats a six-character code for display, e.g. `K7M-4QX`. Invalid or
/// unexpected lengths are returned trimmed and uppercased.
String formatDevicePairingCode(String raw) {
  final normalized = normalizeDevicePairingCode(raw);
  if (normalized.isNotEmpty) {
    return '${normalized.substring(0, 3)}-${normalized.substring(3)}';
  }
  return raw.trim().toUpperCase();
}

class DevicePairingException implements Exception {
  final String message;
  const DevicePairingException(this.message);
  @override
  String toString() => message;
}

class PairingUser {
  final int? id;
  final String? name;
  final String? username;
  final String? email;
  final String? role;

  const PairingUser({this.id, this.name, this.username, this.email, this.role});

  factory PairingUser.fromJson(Map<String, dynamic> json) {
    final rawId = json['id'];
    return PairingUser(
      id: rawId is num ? rawId.toInt() : int.tryParse('$rawId'),
      name: json['name']?.toString(),
      username: json['username']?.toString(),
      email: json['email']?.toString(),
      role: json['role']?.toString(),
    );
  }
}

class PairingStart {
  final String deviceCode;
  final String userCode;
  final String verificationUri;
  final String verificationUriComplete;
  final int expiresIn;
  final int interval;

  const PairingStart({
    required this.deviceCode,
    required this.userCode,
    required this.verificationUri,
    required this.verificationUriComplete,
    required this.expiresIn,
    required this.interval,
  });

  String get groupedCode => formatDevicePairingCode(userCode);
  String get verificationUrl => verificationUriComplete.isNotEmpty
      ? verificationUriComplete
      : verificationUri;

  factory PairingStart.fromJson(Map<String, dynamic> json) {
    final map = _unwrap(json);
    final deviceCode = _pickString(map, 'device_code');
    final rawUserCode = _pickString(map, 'user_code');
    final userCode = normalizeDevicePairingCode(rawUserCode);
    final verificationUri = _pickString(map, 'verification_uri');
    var verificationUriComplete = _pickString(
      map,
      'verification_uri_complete',
      required: false,
    );
    if (verificationUriComplete.isEmpty &&
        verificationUri.isNotEmpty &&
        userCode.isNotEmpty) {
      verificationUriComplete = '$verificationUri?code=$userCode';
    }
    final expiresIn = _pickInt(map, 'expires_in');
    final interval = _pickInt(map, 'interval');
    if (deviceCode.isEmpty || userCode.isEmpty || verificationUri.isEmpty) {
      throw const DevicePairingException(
        'Server returned an incomplete pairing response.',
      );
    }
    if (expiresIn <= 0 || interval <= 0) {
      throw const DevicePairingException(
        'Server returned an invalid pairing lifetime.',
      );
    }
    return PairingStart(
      deviceCode: deviceCode,
      userCode: userCode,
      verificationUri: verificationUri,
      verificationUriComplete: verificationUriComplete,
      expiresIn: expiresIn,
      interval: interval,
    );
  }
}

enum PairingPollStatus {
  approved,
  pending,
  slowDown,
  accessDenied,
  expiredToken,
  invalidGrant,
}

class PairingPollResult {
  final PairingPollStatus status;
  final String? token;
  final PairingUser? user;
  final int? expiresIn;
  final String? cookieName;
  final int? retryAfter;
  final String? errorDescription;

  const PairingPollResult({
    required this.status,
    this.token,
    this.user,
    this.expiresIn,
    this.cookieName,
    this.retryAfter,
    this.errorDescription,
  });

  bool get isApproved => status == PairingPollStatus.approved;
}

Map<String, dynamic> _unwrap(Map<dynamic, dynamic> json) {
  final data = json['data'];
  if (data is Map) return data.cast<String, dynamic>();
  return json.cast<String, dynamic>();
}

String _pickString(
  Map<String, dynamic> map,
  String key, {
  bool required = true,
}) {
  final value = map[key]?.toString().trim() ?? '';
  if (required && value.isEmpty) {
    throw const DevicePairingException(
      'Server returned an incomplete pairing response.',
    );
  }
  return value;
}

int _pickInt(Map<String, dynamic> map, String key) {
  final raw = map[key];
  if (raw is num) return raw.toInt();
  if (raw is String) return int.tryParse(raw) ?? 0;
  return 0;
}

/// Client for the Device Pairing v1 endpoints. Uses the app's Dio stack and
/// accepts either a top-level response or one wrapped in `{"data": ...}`.
class DevicePairingClient {
  final Dio dio;
  DevicePairingClient({Dio? dioInstance})
      : dio = dioInstance ??
            Dio(
              BaseOptions(
                connectTimeout: const Duration(seconds: 12),
                receiveTimeout: const Duration(seconds: 12),
              ),
            );

  String _base(String serverUrl) {
    var base = serverUrl.trim();
    if (base.isEmpty) base = dio.options.baseUrl.trim();
    if (base.endsWith('/')) base = base.substring(0, base.length - 1);
    if (base.isEmpty) {
      throw const DevicePairingException('Choose a RedChef server first.');
    }
    return base;
  }

  Future<PairingStart> start(String serverUrl, {String? deviceName}) async {
    final base = _base(serverUrl);
    final body = <String, dynamic>{
      if (deviceName != null && deviceName.trim().isNotEmpty)
        'device_name': deviceName.trim(),
    };
    try {
      final r = await dio.post(
        '$base/auth/device/start',
        data: body,
        options: Options(
          validateStatus: (s) => s != null && s < 500,
          headers: {'Accept': 'application/json'},
        ),
      );
      if (r.statusCode != 200) {
        throw DevicePairingException(
          _errorMessage(r.data, fallback: 'Could not start pairing.'),
        );
      }
      final data = r.data;
      if (data is! Map) {
        throw const DevicePairingException('Unexpected response from server.');
      }
      return PairingStart.fromJson(data.cast<String, dynamic>());
    } on DioException {
      rethrow;
    } on DevicePairingException {
      rethrow;
    } catch (_) {
      throw const DevicePairingException('Could not start pairing.');
    }
  }

  Future<PairingPollResult> poll(String serverUrl, String deviceCode) async {
    final base = _base(serverUrl);
    final r = await dio.post(
      '$base/auth/device/poll',
      data: {'device_code': deviceCode},
      options: Options(
        validateStatus: (s) => s != null && s < 500,
        headers: {'Accept': 'application/json'},
      ),
    );
    final map = r.data is Map ? _unwrap(r.data as Map) : <String, dynamic>{};
    if (r.statusCode == 200) {
      final token = (map['session'] ?? map['token'])?.toString().trim() ?? '';
      if (token.isEmpty) {
        throw const DevicePairingException('Server did not return a session.');
      }
      final userMap = map['user'];
      return PairingPollResult(
        status: PairingPollStatus.approved,
        token: token,
        user: userMap is Map
            ? PairingUser.fromJson(userMap.cast<String, dynamic>())
            : null,
        expiresIn: map['expires_in'] is num
            ? (map['expires_in'] as num).toInt()
            : null,
        cookieName: map['cookie_name']?.toString(),
      );
    }
    if (r.statusCode == 429) {
      return PairingPollResult(
        status: PairingPollStatus.slowDown,
        retryAfter: _retryAfter(r, 30),
        errorDescription: 'Too many checks. Waiting a little longer…',
      );
    }
    final error = map['error']?.toString() ?? '';
    final description = map['error_description']?.toString();
    switch (error) {
      case 'authorization_pending':
        return PairingPollResult(
          status: PairingPollStatus.pending,
          retryAfter: _retryAfter(r, 2),
          errorDescription: description,
        );
      case 'slow_down':
        return PairingPollResult(
          status: PairingPollStatus.slowDown,
          retryAfter: _retryAfter(r, 5),
          errorDescription: description,
        );
      case 'access_denied':
        return PairingPollResult(
          status: PairingPollStatus.accessDenied,
          errorDescription: description,
        );
      case 'expired_token':
        return PairingPollResult(
          status: PairingPollStatus.expiredToken,
          errorDescription: description,
        );
      case 'invalid_grant':
        return PairingPollResult(
          status: PairingPollStatus.invalidGrant,
          errorDescription: description,
        );
      default:
        throw DevicePairingException(
          description ??
              (error.isNotEmpty ? error : 'Unexpected response from server.'),
        );
    }
  }

  int _retryAfter(Response r, int fallback) {
    final raw = r.headers.value('retry-after');
    final parsed = int.tryParse(raw?.trim() ?? '');
    if (parsed != null && parsed >= 0) return parsed;
    return fallback;
  }

  String _errorMessage(dynamic data, {required String fallback}) {
    if (data is Map) {
      final map = _unwrap(data);
      final description = map['error_description']?.toString();
      if (description != null && description.isNotEmpty) return description;
      final error = map['error']?.toString();
      if (error != null && error.isNotEmpty) return error;
    }
    return fallback;
  }
}

/// App-wide pairing client; widget tests can override this provider.
final devicePairingClientProvider = Provider<DevicePairingClient>((ref) {
  final api = ref.watch(apiClientProvider);
  return DevicePairingClient(dioInstance: api.dio);
});
