import 'dart:convert';
import 'dart:io';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:image_picker/image_picker.dart';
import 'package:redchef/src/api/api_client.dart';
import 'package:redchef/src/api/models.dart';
import 'package:redchef/src/auth/auth_provider.dart';
import 'package:redchef/src/media/gallery_saver.dart';
import 'package:redchef/src/screens/composer_screen.dart';

class _FakeAuthNotifier extends AuthNotifier {
  _FakeAuthNotifier() : super(ApiClient()) {
    state = AuthState(
      loading: false,
      me: MeResponse(
        authenticated: true,
        id: 1,
        email: 'cook@example.com',
        role: 'normal',
        paid: true,
      ),
    );
  }
}

const _onePixelPngBase64 =
    'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk'
    '+A8AAQUBAScY42YAAAAASUVORK5CYII=';

Dio _mockDio({required List<RequestOptions> postRequests}) {
  final dio = Dio(BaseOptions(baseUrl: 'https://redchef.example'));
  dio.interceptors.add(InterceptorsWrapper(onRequest: (o, h) {
    if (o.uri.path.endsWith('/api/auth/me')) {
      return h.resolve(Response(
        requestOptions: o,
        statusCode: 200,
        data: {
          'authenticated': true,
          'id': 1,
          'email': 'cook@example.com',
          'role': 'normal',
          'paid': true,
        },
      ));
    }
    if (o.uri.path.endsWith('/api/posts') && o.method == 'POST') {
      postRequests.add(o);
      return h.resolve(Response(
        requestOptions: o,
        statusCode: 200,
        data: {'id': 1},
      ));
    }
    return h.next(o);
  }));
  return dio;
}

void main() {
  group('pickImageForComposer', () {
    test('camera capture saves the photo to the gallery once', () async {
      final saved = <String>[];
      final picked = await pickImageForComposer(
        source: ImageSource.camera,
        pick: (_) async => XFile('/tmp/capture.jpg'),
        saveToGallery: (path) async => saved.add(path),
      );

      expect(picked?.path, '/tmp/capture.jpg');
      expect(saved, ['/tmp/capture.jpg']);
    });

    test('gallery pick is not re-saved to the gallery', () async {
      final saved = <String>[];
      final picked = await pickImageForComposer(
        source: ImageSource.gallery,
        pick: (_) async => XFile('/tmp/existing.jpg'),
        saveToGallery: (path) async => saved.add(path),
      );

      expect(picked?.path, '/tmp/existing.jpg');
      expect(saved, isEmpty);
    });

    test('cancelled camera pick does not save', () async {
      final saved = <String>[];
      final picked = await pickImageForComposer(
        source: ImageSource.camera,
        pick: (_) async => null,
        saveToGallery: (path) async => saved.add(path),
      );

      expect(picked, isNull);
      expect(saved, isEmpty);
    });

    test('gallery save failure still returns the picked file', () async {
      final picked = await pickImageForComposer(
        source: ImageSource.camera,
        pick: (_) async => XFile('/tmp/capture.jpg'),
        saveToGallery: (_) async => throw StateError('permission denied'),
      );

      expect(picked?.path, '/tmp/capture.jpg');
    });
  });

  testWidgets(
      'failed gallery save still shows preview and submits camera photo',
      (tester) async {
    final dir = Directory.systemTemp.createTempSync('redchef-composer-test');
    addTearDown(() => dir.deleteSync(recursive: true));
    final photo = File('${dir.path}/capture.png')
      ..writeAsBytesSync(base64Decode(_onePixelPngBase64));

    final postRequests = <RequestOptions>[];
    final api = ApiClient(dioInstance: _mockDio(postRequests: postRequests));
    api.setBaseUrlSync('https://redchef.example');

    final overrides = [
      apiClientProvider.overrideWithValue(api),
      authProvider.overrideWith((ref) => _FakeAuthNotifier()),
      imagePickerProvider
          .overrideWithValue((source) async => XFile(photo.path)),
      gallerySaverProvider
          .overrideWithValue((path) async => throw StateError('denied')),
    ];

    final router = GoRouter(
      initialLocation: '/composer',
      routes: [
        GoRoute(
          path: '/',
          builder: (_, __) => const Scaffold(body: Text('Home')),
          routes: [
            GoRoute(
              path: 'composer',
              builder: (_, __) => const ComposerScreen(),
            ),
          ],
        ),
      ],
    );
    addTearDown(router.dispose);

    await tester.pumpWidget(
      ProviderScope(
        overrides: overrides,
        child: MaterialApp.router(routerConfig: router),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.text('Camera'));
    await tester.pump();
    await tester.pump();

    expect(find.text('No media selected'), findsNothing);
    expect(find.byType(Image), findsOneWidget);
    expect(find.text('Clear'), findsOneWidget);

    await tester.enterText(find.byType(TextField).first, 'Camera Soup');
    final publish = find.text('Publish post');
    await tester.ensureVisible(publish);
    // MultipartFile.fromFile does real file I/O, so drive the tap in runAsync
    // instead of pumpAndSettle (the saving spinner never settles while pending).
    await tester.runAsync(() async {
      await tester.tap(publish);
      await Future<void>.delayed(const Duration(milliseconds: 500));
    });
    await tester.pump();

    expect(postRequests, hasLength(1));
    final form = postRequests.single.data as FormData;
    expect(form.files.map((f) => f.key), contains('file'));
    expect(form.files.first.value.filename, 'capture.png');
    expect(find.text('Home'), findsOneWidget);
  });
}
