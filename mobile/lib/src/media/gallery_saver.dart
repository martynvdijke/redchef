import 'dart:typed_data';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:gal/gal.dart';
import 'package:image_picker/image_picker.dart';

/// Saves the media file at [path] to the device gallery.
typedef GallerySaver = Future<void> Function(String path);

/// Saves raw image [bytes] to the device gallery under [name] (without extension).
typedef GalleryBytesSaver = Future<void> Function(Uint8List bytes, {String? name});

/// Picks a single image for the given [source].
typedef PickImage = Future<XFile?> Function(ImageSource source);

Future<void> saveImageToGallery(String path) => Gal.putImage(path);

/// Saves image [bytes] to the gallery. gal detects the file extension from
/// the bytes and requests gallery permission itself when needed.
Future<void> saveImageBytesToGallery(Uint8List bytes, {String? name}) {
  return Gal.putImageBytes(bytes, name: name ?? 'image');
}

Future<XFile?> pickComposerImage(ImageSource source) {
  return ImagePicker()
      .pickImage(source: source, imageQuality: 85, maxWidth: 2048);
}

/// Overridable seam so tests can observe/fail gallery saves without platform channels.
final gallerySaverProvider =
    Provider<GallerySaver>((ref) => saveImageToGallery);

/// Overridable seam so tests can observe/fail bytes saves without platform channels.
final galleryBytesSaverProvider =
    Provider<GalleryBytesSaver>((ref) => saveImageBytesToGallery);

/// Overridable seam so tests can fake the image picker without platform channels.
final imagePickerProvider = Provider<PickImage>((ref) => pickComposerImage);

/// Picks an image for the composer. Camera captures are copied to the device
/// gallery; gallery picks already live on the device and are not re-saved.
/// Saving is best-effort: a failure never blocks preview or upload.
Future<XFile?> pickImageForComposer({
  required ImageSource source,
  required PickImage pick,
  required GallerySaver saveToGallery,
}) async {
  final picked = await pick(source);
  if (picked == null) return null;
  if (source == ImageSource.camera) {
    try {
      await saveToGallery(picked.path);
    } catch (_) {
      // The picked file is still usable for preview and upload.
    }
  }
  return picked;
}
