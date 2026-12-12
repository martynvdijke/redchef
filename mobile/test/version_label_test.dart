import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:package_info_plus/package_info_plus.dart';
import 'package:redchef/src/widgets/version_label.dart';

void main() {
  testWidgets('shows the installed version and build number', (tester) async {
    PackageInfo.setMockInitialValues(
      appName: 'RedChef',
      packageName: 'xyz.vandijke.redchef',
      version: '1.31.0',
      buildNumber: '1030003',
      buildSignature: '',
    );

    await tester.pumpWidget(
      const MaterialApp(home: Scaffold(body: VersionLabel())),
    );
    await tester.pumpAndSettle();

    expect(find.text('Version 1.31.0 (1030003)'), findsOneWidget);
  });
}
