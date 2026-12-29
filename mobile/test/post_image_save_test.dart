import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:redchef/src/api/api_client.dart';
import 'package:redchef/src/api/models.dart';
import 'package:redchef/src/auth/auth_provider.dart';
import 'package:redchef/src/media/gallery_saver.dart';
import 'package:redchef/src/media/post_image_saver.dart';
import 'package:redchef/src/screens/detail_screen.dart';
import 'package:redchef/src/screens/feed_screen.dart';

Post _post({
  int id = 1,
  String mediaType = 'photo',
  bool locked = false,
  bool unlocked = true,
  String? mediaUrl = '/uploads/p1.jpg',
}) {
  return Post(
    id: id,
    title: 'Post $id',
    description: 'Tasty',
    mediaType: mediaType,
    filename: 'p$id.jpg',
    thumbnail: 'thumb.jpg',
    locked: locked,
    processing: false,
    createdAt: DateTime.utc(2026, 1, 1),
    recipe: RecipeData.fromJson(const {}),
    tags: const ['tag'],
    status: 'published',
    mediaUrl: mediaUrl,
    unlocked: unlocked,
    favourited: false,
    favouriteCount: 0,
    tipCount: 0,
    linkedPosts: const [],
  );
}

Map<String, dynamic> _postJson({
  int id = 1,
  String? title,
  String mediaType = 'photo',
  bool locked = false,
  bool unlocked = true,
  String? mediaUrl = '/uploads/p1.jpg',
}) {
  return {
    'id': id,
    'title': title ?? 'Post $id',
    'description': 'Tasty',
    'media_type': mediaType,
    'filename': 'p$id.jpg',
    'thumbnail': 'thumb.jpg',
    'locked': locked,
    'processing': false,
    'created_at': '2026-01-01T12:00:00Z',
    'recipe': <String, dynamic>{},
    'tags': ['tag'],
    'status': 'published',
    'media_url': mediaUrl,
    'unlocked': unlocked,
    'favourited': false,
    'favourite_count': 0,
    'tip_count': 0,
    'linked_posts': [],
  };
}

class _Harness {
  final List<RequestOptions> imageRequests = [];
  final List<Uint8List> savedBytes = [];
  final List<String?> savedNames = [];
  final Dio dio;
  bool failSave = false;

  _Harness({required List<Map<String, dynamic>> posts}) : dio = Dio(BaseOptions(baseUrl: 'http://example.com')) {
    dio.interceptors.add(InterceptorsWrapper(onRequest: (o, h) {
      final path = o.uri.path;
      if (path == '/api/tags') {
        return h.resolve(Response(requestOptions: o, statusCode: 200, data: []));
      }
      if (path == '/api/auth/me') {
        return h.resolve(Response(requestOptions: o, statusCode: 200, data: {'authenticated': false}));
      }
      if (path == '/api/posts') {
        return h.resolve(Response(
          requestOptions: o,
          statusCode: 200,
          data: posts,
          headers: Headers.fromMap({'x-total-count': ['${posts.length}']}),
        ));
      }
      if (path == '/api/posts/1') {
        return h.resolve(Response(requestOptions: o, statusCode: 200, data: _postJson()));
      }
      if (path == '/api/posts/1/comments') {
        return h.resolve(Response(requestOptions: o, statusCode: 200, data: []));
      }
      if (path.startsWith('/uploads/')) {
        imageRequests.add(o);
        return h.resolve(Response(
          requestOptions: o,
          statusCode: 200,
          data: Uint8List.fromList(const [1, 2, 3, 4]),
        ));
      }
      if (path == '/api/favourites/1' || path.startsWith('/api/posts/1/favourite')) {
        return h.resolve(Response(requestOptions: o, statusCode: 200, data: {}));
      }
      return h.resolve(Response(requestOptions: o, statusCode: 200, data: {}));
    }));
  }

  Future<void> saveBytes(Uint8List bytes, {String? name}) async {
    if (failSave) throw StateError('permission denied');
    savedBytes.add(bytes);
    savedNames.add(name);
  }

  Widget app({required Widget home, String? initialLocation}) {
    final api = ApiClient(dioInstance: dio);
    api.setBaseUrlSync('http://example.com');
    final router = GoRouter(
      initialLocation: initialLocation ?? '/',
      routes: [
        GoRoute(
          path: '/',
          builder: (_, __) => home,
          routes: [
            GoRoute(
              path: 'post/:id',
              builder: (_, state) => Scaffold(body: Text('detail ${state.pathParameters['id']}')),
            ),
          ],
        ),
      ],
    );
    addTearDown(router.dispose);
    return ProviderScope(
      overrides: [
        apiClientProvider.overrideWithValue(api),
        galleryBytesSaverProvider.overrideWithValue(saveBytes),
      ],
      child: MaterialApp.router(routerConfig: router),
    );
  }
}

void main() {
  group('canSavePostImage', () {
    test('allows unlocked photos with a URL', () {
      expect(canSavePostImage(_post(), 'http://example.com/uploads/p1.jpg'), isTrue);
    });

    test('allows unlocked paywalled photos when unlocked', () {
      expect(canSavePostImage(_post(locked: true, unlocked: true), 'http://x/p.jpg'), isTrue);
    });

    test('rejects videos', () {
      expect(canSavePostImage(_post(mediaType: 'video'), 'http://x/p.mp4'), isFalse);
    });

    test('rejects locked, not-unlocked previews', () {
      expect(canSavePostImage(_post(locked: true, unlocked: false), 'http://x/preview.jpg'), isFalse);
    });

    test('rejects empty media URL', () {
      expect(canSavePostImage(_post(mediaUrl: null), ''), isFalse);
    });
  });

  group('savePostImageToGallery', () {
    test('downloads bytes from the resolved URL and saves with deterministic name', () async {
      final requests = <RequestOptions>[];
      final dio = Dio(BaseOptions(baseUrl: 'http://example.com'));
      dio.interceptors.add(InterceptorsWrapper(onRequest: (o, h) {
        requests.add(o);
        return h.resolve(Response(
          requestOptions: o,
          statusCode: 200,
          data: Uint8List.fromList(const [9, 8, 7]),
        ));
      }));
      Uint8List? savedBytes;
      String? savedName;

      await savePostImageToGallery(
        dio: dio,
        imageUrl: 'http://example.com/uploads/p42.jpg',
        postId: 42,
        saveBytes: (bytes, {name}) async {
          savedBytes = bytes;
          savedName = name;
        },
      );

      expect(requests, hasLength(1));
      expect(requests.single.uri.toString(), 'http://example.com/uploads/p42.jpg');
      expect(requests.single.responseType, ResponseType.bytes);
      expect(savedBytes, [9, 8, 7]);
      expect(savedName, postImageSaveName(42));
      expect(savedName, 'redchef_42');
    });

    test('rejects empty URL without hitting the network', () async {
      final dio = Dio();
      await expectLater(
        savePostImageToGallery(
          dio: dio,
          imageUrl: '',
          postId: 1,
          saveBytes: (bytes, {name}) async {},
        ),
        throwsArgumentError,
      );
    });

    test('rejects empty response data', () async {
      final dio = Dio(BaseOptions(baseUrl: 'http://example.com'));
      dio.interceptors.add(InterceptorsWrapper(onRequest: (o, h) {
        return h.resolve(Response(requestOptions: o, statusCode: 200, data: <int>[]));
      }));
      await expectLater(
        savePostImageToGallery(
          dio: dio,
          imageUrl: 'http://example.com/uploads/empty.jpg',
          postId: 1,
          saveBytes: (bytes, {name}) async {},
        ),
        throwsStateError,
      );
    });
  });

  group('feed save picture', () {
    testWidgets('shows Save only for photos and saves bytes without navigating', (tester) async {
      final h = _Harness(posts: [
        _postJson(id: 1, title: 'Photo Post'),
        _postJson(id: 2, title: 'Video Post', mediaType: 'video', mediaUrl: '/uploads/p2.jpg'),
        _postJson(id: 3, title: 'Locked Post', locked: true, unlocked: false),
      ]);

      await tester.pumpWidget(h.app(home: const FeedScreen()));
      await tester.pumpAndSettle(const Duration(seconds: 2));

      expect(find.text('Photo Post'), findsOneWidget);
      expect(find.byIcon(Icons.download_for_offline_outlined), findsOneWidget);

      await tester.tap(find.byIcon(Icons.download_for_offline_outlined));
      await tester.pumpAndSettle();

      expect(h.imageRequests, hasLength(1));
      expect(h.imageRequests.single.uri.toString(), 'http://example.com/uploads/p1.jpg');
      expect(h.savedBytes.single, [1, 2, 3, 4]);
      expect(h.savedNames, [postImageSaveName(1)]);
      expect(find.text('Picture saved to device'), findsOneWidget);
      // Save tap must not open the post detail.
      expect(find.text('Photo Post'), findsOneWidget);
      expect(find.text('detail 1'), findsNothing);
    });

    testWidgets('save failure shows non-fatal error and stays on feed', (tester) async {
      final h = _Harness(posts: [_postJson(id: 1, title: 'Photo Post')]);
      h.failSave = true;

      await tester.pumpWidget(h.app(home: const FeedScreen()));
      await tester.pumpAndSettle(const Duration(seconds: 2));

      await tester.tap(find.byIcon(Icons.download_for_offline_outlined));
      await tester.pumpAndSettle();

      expect(find.text('Could not save picture'), findsOneWidget);
      expect(find.text('Photo Post'), findsOneWidget);
    });

    testWidgets('card tap still opens detail and favourite still works', (tester) async {
      final h = _Harness(posts: [_postJson(id: 1, title: 'Photo Post')]);
      await tester.pumpWidget(h.app(home: const FeedScreen()));
      await tester.pumpAndSettle(const Duration(seconds: 2));

      await tester.tap(find.byIcon(Icons.favorite_border));
      await tester.pump();
      expect(find.text('Log in to favourite posts'), findsOneWidget);
      expect(find.text('detail 1'), findsNothing);

      await tester.tap(find.text('Photo Post'));
      await tester.pumpAndSettle();
      expect(find.text('detail 1'), findsOneWidget);
    });
  });

  group('detail save picture', () {
    testWidgets('app bar Save fetches and saves the photo', (tester) async {
      final h = _Harness(posts: [_postJson(id: 1)]);
      await tester.pumpWidget(h.app(home: const DetailScreen(postId: 1), initialLocation: '/'));
      await tester.pumpAndSettle(const Duration(seconds: 2));

      expect(find.byTooltip('Save picture to device'), findsOneWidget);
      await tester.tap(find.byTooltip('Save picture to device'));
      await tester.pumpAndSettle();

      expect(h.imageRequests, hasLength(1));
      expect(h.imageRequests.single.uri.toString(), 'http://example.com/uploads/p1.jpg');
      expect(h.savedBytes.single, [1, 2, 3, 4]);
      expect(h.savedNames, [postImageSaveName(1)]);
      expect(find.text('Picture saved to device'), findsOneWidget);
    });

    testWidgets('detail save failure is non-fatal', (tester) async {
      final h = _Harness(posts: [_postJson(id: 1)]);
      h.failSave = true;
      await tester.pumpWidget(h.app(home: const DetailScreen(postId: 1)));
      await tester.pumpAndSettle(const Duration(seconds: 2));

      await tester.tap(find.byTooltip('Save picture to device'));
      await tester.pumpAndSettle();

      expect(find.text('Could not save picture'), findsOneWidget);
      expect(find.text('Post 1'), findsWidgets);
    });
  });
}
