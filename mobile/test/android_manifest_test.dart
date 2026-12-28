import 'dart:io';

import 'package:flutter_test/flutter_test.dart';

void main() {
  final manifest =
      File('android/app/src/main/AndroidManifest.xml').readAsStringSync();
  final gradle = File('android/app/build.gradle.kts').readAsStringSync();

  test('manifest grants INTERNET', () {
    expect(manifest, contains('android.permission.INTERNET'));
  });

  test('manifest grants scoped WRITE_EXTERNAL_STORAGE for gallery saves', () {
    expect(
      manifest,
      contains(
        '<uses-permission android:name="android.permission.WRITE_EXTERNAL_STORAGE" android:maxSdkVersion="29" />',
      ),
    );
  });

  test('manifest disables cleartext HTTP for release builds', () {
    expect(manifest, contains('android:usesCleartextTraffic="false"'));
  });

  test('release build wires key.properties signing with a debug fallback', () {
    expect(gradle, contains('key.properties'));
    expect(gradle, contains('releaseSigningConfig'));
    expect(gradle, contains('signingConfigs.getByName("debug")'));
  });

  test('manifest registers the redchef://auth callback activity', () {
    expect(manifest, contains('com.linusu.flutter_web_auth_2.CallbackActivity'));
    expect(manifest, contains('android:exported="true"'));
    expect(manifest, contains('android:scheme="redchef"'));
    expect(manifest, contains('android:host="auth"'));
    expect(manifest, contains('android.intent.action.VIEW'));
    expect(manifest, contains('android.intent.category.BROWSABLE'));
  });
}
