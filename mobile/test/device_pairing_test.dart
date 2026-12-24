import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:redchef/src/api/api_client.dart';
import 'package:redchef/src/api/device_pairing.dart';
import 'package:redchef/src/auth/auth_provider.dart';
import 'package:redchef/src/screens/login_screen.dart';

const _startJson = {
  'device_code': 'device-code-abc',
  'user_code': 'K7M4QX',
  'verification_uri': 'https://redchef.example/auth/device',
  'verification_uri_complete':
      'https://redchef.example/auth/device?code=K7M4QX',
  'expires_in': 600,
  'interval': 2,
};

Dio _mockApiDio() {
  final dio = Dio(BaseOptions(baseUrl: 'http://example.com'));
  dio.interceptors.add(
    InterceptorsWrapper(
      onRequest: (o, h) {
        final path = o.uri.path;
        if (path.endsWith('/api/auth/oidc/status')) {
          return h.resolve(
            Response(
              requestOptions: o,
              statusCode: 200,
              data: {'enabled': false},
            ),
          );
        }
        if (path.endsWith('/api/auth/config')) {
          return h.resolve(
            Response(
              requestOptions: o,
              statusCode: 200,
              data: {
                'demo': {'enabled': false},
              },
            ),
          );
        }
        if (path.endsWith('/api/auth/me')) {
          return h.resolve(
            Response(
              requestOptions: o,
              statusCode: 200,
              data: {
                'authenticated': true,
                'id': 7,
                'email': 'cook@example.com',
                'role': 'normal',
                'paid': false,
              },
            ),
          );
        }
        return h.next(o);
      },
    ),
  );
  return dio;
}

class _FakePairingClient extends DevicePairingClient {
  _FakePairingClient(this.startResult, this.polls) : super(dioInstance: Dio());
  final PairingStart startResult;
  final List<PairingPollResult> polls;
  int startCalls = 0;
  int pollCalls = 0;
  String? lastServerUrl;
  String? lastDeviceName;

  @override
  Future<PairingStart> start(String serverUrl, {String? deviceName}) async {
    startCalls++;
    lastServerUrl = serverUrl;
    lastDeviceName = deviceName;
    return startResult;
  }

  @override
  Future<PairingPollResult> poll(String serverUrl, String deviceCode) async {
    pollCalls++;
    lastServerUrl = serverUrl;
    if (polls.isEmpty) {
      return const PairingPollResult(
        status: PairingPollStatus.pending,
        retryAfter: 2,
      );
    }
    if (polls.length == 1) return polls.removeAt(0);
    return polls.removeAt(0);
  }
}

PairingStart _startResult() =>
    PairingStart.fromJson(Map<String, dynamic>.from(_startJson));

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  setUp(() {
    FlutterSecureStorage.setMockInitialValues({});
  });

  group('device pairing code helpers', () {
    test('alphabet is 32 characters and excludes ambiguous characters', () {
      expect(devicePairingAlphabet.length, 32);
      for (final banned in ['I', 'O', '0', '1']) {
        expect(devicePairingAlphabet.contains(banned), isFalse);
      }
    });

    test('normalizes and formats user codes', () {
      expect(normalizeDevicePairingCode('K7M4QX'), 'K7M4QX');
      expect(normalizeDevicePairingCode('k7m-4qx'), 'K7M4QX');
      expect(normalizeDevicePairingCode(' k7m 4qx '), 'K7M4QX');
      expect(normalizeDevicePairingCode('k7m_4qx'), 'K7M4QX');
      expect(formatDevicePairingCode('K7M4QX'), 'K7M-4QX');
      expect(formatDevicePairingCode('k7m-4qx'), 'K7M-4QX');
      expect(normalizeDevicePairingCode('K7M4Q'), '');
      expect(normalizeDevicePairingCode('K7M4QXX'), '');
      expect(normalizeDevicePairingCode('ABC123'), '');
      expect(normalizeDevicePairingCode('K7M4QI'), '');
    });
  });

  group('DevicePairingClient', () {
    test('start parses top-level response and sends device name', () async {
      Map<String, dynamic>? sent;
      String? path;
      final dio = Dio(BaseOptions(baseUrl: 'http://unused'));
      dio.interceptors.add(
        InterceptorsWrapper(
          onRequest: (o, h) {
            path = o.uri.toString();
            sent = Map<String, dynamic>.from(o.data as Map);
            return h.resolve(
              Response(requestOptions: o, statusCode: 200, data: _startJson),
            );
          },
        ),
      );
      final client = DevicePairingClient(dioInstance: dio);
      final start = await client.start(
        'https://redchef.example/',
        deviceName: 'Living Room TV',
      );
      expect(path, 'https://redchef.example/auth/device/start');
      expect(sent, {'device_name': 'Living Room TV'});
      expect(start.deviceCode, 'device-code-abc');
      expect(start.userCode, 'K7M4QX');
      expect(start.groupedCode, 'K7M-4QX');
      expect(start.verificationUri, 'https://redchef.example/auth/device');
      expect(
        start.verificationUriComplete,
        'https://redchef.example/auth/device?code=K7M4QX',
      );
      expect(start.expiresIn, 600);
      expect(start.interval, 2);
    });

    test('start accepts data-wrapped response', () async {
      final dio = Dio();
      dio.interceptors.add(
        InterceptorsWrapper(
          onRequest: (o, h) {
            return h.resolve(
              Response(
                requestOptions: o,
                statusCode: 200,
                data: {'data': _startJson},
              ),
            );
          },
        ),
      );
      final client = DevicePairingClient(dioInstance: dio);
      final start = await client.start('https://redchef.example');
      expect(start.userCode, 'K7M4QX');
    });

    test('start maps server errors', () async {
      final dio = Dio();
      dio.interceptors.add(
        InterceptorsWrapper(
          onRequest: (o, h) {
            return h.resolve(
              Response(
                requestOptions: o,
                statusCode: 400,
                data: {
                  'error': 'invalid_request',
                  'error_description': 'Bad request body',
                },
              ),
            );
          },
        ),
      );
      final client = DevicePairingClient(dioInstance: dio);
      await expectLater(
        client.start('https://redchef.example'),
        throwsA(
          isA<DevicePairingException>().having(
            (e) => e.message,
            'message',
            'Bad request body',
          ),
        ),
      );
    });

    test(
      'poll maps pending, slow_down, denied, expired and invalid responses',
      () async {
        var responseStatus = 400;
        Map<String, dynamic> responseBody = {};
        Map<String, List<String>> responseHeaders = {};

        final dio = Dio();
        dio.interceptors.add(
          InterceptorsWrapper(
            onRequest: (o, h) {
              return h.resolve(
                Response(
                  requestOptions: o,
                  statusCode: responseStatus,
                  data: responseBody,
                  headers: Headers.fromMap(responseHeaders),
                ),
              );
            },
          ),
        );
        final client = DevicePairingClient(dioInstance: dio);

        responseBody = {'error': 'authorization_pending'};
        responseHeaders = {
          'retry-after': ['2'],
        };
        var result = await client.poll(
          'https://redchef.example',
          'device-code-abc',
        );
        expect(result.status, PairingPollStatus.pending);
        expect(result.retryAfter, 2);

        responseBody = {'error': 'slow_down'};
        responseHeaders = {
          'retry-after': ['5'],
        };
        result = await client.poll(
          'https://redchef.example',
          'device-code-abc',
        );
        expect(result.status, PairingPollStatus.slowDown);
        expect(result.retryAfter, 5);

        responseBody = {'error': 'access_denied'};
        responseHeaders = {};
        result = await client.poll(
          'https://redchef.example',
          'device-code-abc',
        );
        expect(result.status, PairingPollStatus.accessDenied);

        responseBody = {'error': 'expired_token'};
        result = await client.poll(
          'https://redchef.example',
          'device-code-abc',
        );
        expect(result.status, PairingPollStatus.expiredToken);

        responseBody = {'error': 'invalid_grant'};
        result = await client.poll(
          'https://redchef.example',
          'device-code-abc',
        );
        expect(result.status, PairingPollStatus.invalidGrant);
      },
    );

    test('poll parses approved response with session token and user', () async {
      final dio = Dio();
      dio.interceptors.add(
        InterceptorsWrapper(
          onRequest: (o, h) {
            return h.resolve(
              Response(
                requestOptions: o,
                statusCode: 200,
                data: {
                  'session': 'session-token-123',
                  'token': 'session-token-123',
                  'token_type': 'Cookie',
                  'cookie_name': 'session_token',
                  'expires_in': 7776000,
                  'user': {
                    'id': 3,
                    'name': 'cook',
                    'username': 'cook',
                    'email': 'cook@example.com',
                    'role': 'normal',
                  },
                },
              ),
            );
          },
        ),
      );
      final client = DevicePairingClient(dioInstance: dio);
      final result = await client.poll(
        'https://redchef.example',
        'device-code-abc',
      );
      expect(result.isApproved, isTrue);
      expect(result.token, 'session-token-123');
      expect(result.expiresIn, 7776000);
      expect(result.cookieName, 'session_token');
      expect(result.user?.id, 3);
      expect(result.user?.email, 'cook@example.com');
      expect(result.user?.role, 'normal');
    });
  });

  group('LoginScreen device pairing UI', () {
    testWidgets('shows code, instructions, copies code and cancels', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(1200, 2400);
      tester.view.devicePixelRatio = 1.0;
      addTearDown(tester.view.resetPhysicalSize);
      addTearDown(tester.view.resetDevicePixelRatio);
      final api = ApiClient(dioInstance: _mockApiDio());
      api.setBaseUrlSync('https://redchef.example');
      final pairing = _FakePairingClient(_startResult(), []);

      final clipboardCalls = <MethodCall>[];
      final messenger =
          TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
      messenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
        clipboardCalls.add(call);
        return null;
      });
      addTearDown(
        () => messenger.setMockMethodCallHandler(SystemChannels.platform, null),
      );

      await tester.pumpWidget(
        ProviderScope(
          overrides: [
            apiClientProvider.overrideWithValue(api),
            devicePairingClientProvider.overrideWithValue(pairing),
          ],
          child: const MaterialApp(home: LoginScreen()),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('Sign in with code'), findsOneWidget);
      await tester.tap(find.text('Sign in with code'));
      await tester.pump();
      await tester.pump();

      expect(pairing.startCalls, 1);
      expect(pairing.lastServerUrl, 'https://redchef.example');
      expect(find.text('Pair this device'), findsOneWidget);
      expect(find.text('K7M-4QX'), findsOneWidget);
      expect(
        find.textContaining(
          'open https://redchef.example/auth/device and enter this code',
        ),
        findsOneWidget,
      );
      expect(find.text('Open browser'), findsOneWidget);
      expect(find.text('Copy code'), findsOneWidget);
      expect(find.text('Cancel'), findsOneWidget);

      await tester.tap(find.text('Copy code'));
      await tester.pump();
      final copyCall = clipboardCalls.where(
        (c) => c.method == 'Clipboard.setData',
      );
      expect(copyCall, isNotEmpty);
      expect((copyCall.first.arguments as Map)['text'], 'K7M4QX');

      await tester.tap(find.text('Cancel'));
      await tester.pump();
      expect(find.text('Sign in with code'), findsOneWidget);
      expect(find.text('Pair this device'), findsNothing);
    });

    testWidgets('approved poll stores session cookie and navigates home', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(1200, 2400);
      tester.view.devicePixelRatio = 1.0;
      addTearDown(tester.view.resetPhysicalSize);
      addTearDown(tester.view.resetDevicePixelRatio);
      final api = ApiClient(dioInstance: _mockApiDio());
      api.setBaseUrlSync('https://redchef.example');
      final pairing = _FakePairingClient(_startResult(), [
        const PairingPollResult(
          status: PairingPollStatus.approved,
          token: 'session-token-from-pairing',
          user: PairingUser(id: 7, email: 'cook@example.com'),
        ),
      ]);

      final router = GoRouter(
        initialLocation: '/login',
        routes: [
          GoRoute(path: '/login', builder: (_, __) => const LoginScreen()),
          GoRoute(
            path: '/',
            builder: (_, __) => const Scaffold(body: Text('Home feed')),
          ),
        ],
      );
      addTearDown(router.dispose);

      await tester.pumpWidget(
        ProviderScope(
          overrides: [
            apiClientProvider.overrideWithValue(api),
            devicePairingClientProvider.overrideWithValue(pairing),
          ],
          child: MaterialApp.router(routerConfig: router),
        ),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('Sign in with code'));
      await tester.pump();
      await tester.pump();
      expect(find.text('K7M-4QX'), findsOneWidget);

      // Initial poll interval is 2 seconds.
      await tester.pump(const Duration(seconds: 3));
      for (var i = 0;
          i < 20 && find.text('Home feed').evaluate().isEmpty;
          i++) {
        await tester.pump(const Duration(milliseconds: 100));
      }

      expect(pairing.pollCalls, greaterThanOrEqualTo(1));
      expect(api.hasSessionCookie, isTrue);
      expect(find.text('Home feed'), findsOneWidget);
    });

    testWidgets('denied poll stops polling and shows an error', (tester) async {
      tester.view.physicalSize = const Size(1200, 2400);
      tester.view.devicePixelRatio = 1.0;
      addTearDown(tester.view.resetPhysicalSize);
      addTearDown(tester.view.resetDevicePixelRatio);
      final api = ApiClient(dioInstance: _mockApiDio());
      api.setBaseUrlSync('https://redchef.example');
      final pairing = _FakePairingClient(_startResult(), [
        const PairingPollResult(status: PairingPollStatus.accessDenied),
      ]);

      await tester.pumpWidget(
        ProviderScope(
          overrides: [
            apiClientProvider.overrideWithValue(api),
            devicePairingClientProvider.overrideWithValue(pairing),
          ],
          child: const MaterialApp(home: LoginScreen()),
        ),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('Sign in with code'));
      await tester.pump();
      await tester.pump();
      await tester.pump(const Duration(seconds: 3));
      await tester.pump();

      expect(
        find.text('The sign-in request was denied on the other device.'),
        findsOneWidget,
      );
      expect(find.text('Pair this device'), findsNothing);
      expect(pairing.pollCalls, 1);
    });
  });
}
