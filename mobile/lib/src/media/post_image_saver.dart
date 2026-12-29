import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../api/models.dart';
import '../auth/auth_provider.dart';
import 'gallery_saver.dart';

/// Deterministic gallery file name for a post image. `gal` adds the extension
/// detected from the image bytes, so [name] carries no extension.
String postImageSaveName(int postId) => 'redchef_$postId';

/// Whether [post] exposes a picture that may be saved to the device.
///
/// Only photos with a resolvable URL qualify; videos and locked, still-paywalled
/// previews are excluded so save never bypasses the paywall.
bool canSavePostImage(Post post, String imageUrl) {
  if (post.mediaType != 'photo') return false;
  if (imageUrl.isEmpty) return false;
  if (post.locked && !post.unlocked) return false;
  return true;
}

/// Downloads the picture at [imageUrl] and saves the bytes to the device
/// gallery via [saveBytes] under [postImageSaveName].
Future<void> savePostImageToGallery({
  required Dio dio,
  required String imageUrl,
  required int postId,
  required GalleryBytesSaver saveBytes,
}) async {
  if (imageUrl.isEmpty) {
    throw ArgumentError.value(imageUrl, 'imageUrl', 'is empty');
  }
  final res = await dio.get<List<int>>(
    imageUrl,
    options: Options(responseType: ResponseType.bytes),
  );
  final data = res.data;
  if (data == null || data.isEmpty) {
    throw StateError('Image download returned no data');
  }
  final bytes = data is Uint8List ? data : Uint8List.fromList(data);
  await saveBytes(bytes, name: postImageSaveName(postId));
}

/// Fetches and saves a photo post's picture. Overridable in tests; defaults to
/// the app Dio client and the platform gallery saver.
typedef PostImageSaver = Future<void> Function(Post post, String imageUrl);

final postImageSaverProvider = Provider<PostImageSaver>((ref) {
  final api = ref.watch(apiClientProvider);
  final saveBytes = ref.watch(galleryBytesSaverProvider);
  return (post, imageUrl) => savePostImageToGallery(
        dio: api.dio,
        imageUrl: imageUrl,
        postId: post.id,
        saveBytes: saveBytes,
      );
});
