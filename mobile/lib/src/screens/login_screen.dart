import 'dart:async';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_web_auth_2/flutter_web_auth_2.dart';
import 'package:go_router/go_router.dart';
import 'package:url_launcher/url_launcher.dart';

import '../api/device_pairing.dart';
import '../auth/auth_provider.dart';
import '../utils/oidc.dart';

class LoginScreen extends ConsumerStatefulWidget {
  const LoginScreen({super.key});
  @override
  ConsumerState<LoginScreen> createState() => _LoginScreenState();
}

class _LoginScreenState extends ConsumerState<LoginScreen> {
  final emailCtrl = TextEditingController();
  final passCtrl = TextEditingController();
  bool loading = false;
  bool _oidcBusy = false;
  String? error;
  bool oidcEnabled = false;
  bool demoEnabled = false;
  String? demoEmail;
  String? demoPassword;

  // Device pairing flow state.
  bool _pairingStarting = false;
  bool _pairingActive = false;
  PairingStart? _pairing;
  String? _pairingError;
  String _pairingStatus = '';
  Timer? _pairingTimer;
  int _pairingGeneration = 0;
  DateTime? _pairingDeadline;
  Duration _pairingInterval = const Duration(seconds: 2);
  int _pairingRetryAttempt = 0;

  @override
  void initState() {
    super.initState();
    _checkOidc();
    _checkDemoConfig();
  }

  @override
  void dispose() {
    _pairingTimer?.cancel();
    _pairingGeneration++;
    emailCtrl.dispose();
    passCtrl.dispose();
    super.dispose();
  }

  String _pairingErrorMessage(Object e, String fallback) {
    if (e is DevicePairingException) return e.message;
    if (e is DioException) {
      final data = e.response?.data;
      if (data is Map) {
        final desc = data['error_description']?.toString();
        if (desc != null && desc.isNotEmpty) return desc;
        final err = data['error']?.toString();
        if (err != null && err.isNotEmpty) return err;
      }
      return 'Could not reach the server. Check your connection and try again.';
    }
    return fallback;
  }

  Future<void> _startPairing() async {
    final api = ref.read(apiClientProvider);
    final base = (api.baseUrl ?? '').trim();
    if (base.isEmpty) {
      setState(() => error = 'Choose a RedChef server first.');
      return;
    }
    final gen = ++_pairingGeneration;
    _pairingTimer?.cancel();
    setState(() {
      _pairingStarting = true;
      _pairingActive = false;
      _pairing = null;
      _pairingError = null;
      _pairingStatus = 'Starting…';
      error = null;
    });
    try {
      final start = await ref
          .read(devicePairingClientProvider)
          .start(base, deviceName: 'RedChef mobile');
      if (!mounted || gen != _pairingGeneration) return;
      setState(() {
        _pairingStarting = false;
        _pairingActive = true;
        _pairing = start;
        _pairingInterval = Duration(
          seconds: start.interval > 0 ? start.interval : 2,
        );
        _pairingDeadline = DateTime.now().add(
          Duration(seconds: start.expiresIn > 0 ? start.expiresIn : 600),
        );
        _pairingStatus = 'Waiting for approval…';
        _pairingRetryAttempt = 0;
      });
      _schedulePairingPoll(gen, start, _pairingInterval);
    } catch (e) {
      if (!mounted || gen != _pairingGeneration) return;
      setState(() {
        _pairingStarting = false;
        _pairingActive = false;
        _pairing = null;
        _pairingStatus = '';
        error = _pairingErrorMessage(e, 'Could not start pairing.');
      });
    }
  }

  void _schedulePairingPoll(int gen, PairingStart start, Duration delay) {
    _pairingTimer?.cancel();
    _pairingTimer = Timer(delay, () {
      if (!mounted || gen != _pairingGeneration) return;
      _pollPairing(gen, start);
    });
  }

  Future<void> _pollPairing(int gen, PairingStart start) async {
    if (!mounted || gen != _pairingGeneration) return;
    final deadline = _pairingDeadline;
    if (deadline != null && !DateTime.now().isBefore(deadline)) {
      _failPairing(gen, 'The code expired. Start again.');
      return;
    }
    final api = ref.read(apiClientProvider);
    final base = (api.baseUrl ?? '').trim();
    try {
      final result = await ref
          .read(devicePairingClientProvider)
          .poll(base, start.deviceCode);
      if (!mounted || gen != _pairingGeneration) return;
      _pairingRetryAttempt = 0;
      switch (result.status) {
        case PairingPollStatus.approved:
          final token = result.token;
          if (token == null || token.isEmpty) {
            _failPairing(gen, 'Sign-in did not complete. Try again.');
            return;
          }
          _pairingTimer?.cancel();
          await api.setSessionCookie(token);
          await ref.read(authProvider.notifier).refreshMe();
          if (!mounted || gen != _pairingGeneration) return;
          if (ref.read(authProvider).authenticated) {
            setState(() {
              _pairingActive = false;
              _pairingStarting = false;
              _pairing = null;
              _pairingError = null;
              _pairingStatus = '';
            });
            context.go('/');
          } else {
            _failPairing(gen, 'Sign-in did not complete. Try again.');
          }
          return;
        case PairingPollStatus.pending:
          setState(() => _pairingStatus = 'Waiting for approval…');
          _schedulePairingPoll(gen, start, _pairingInterval);
          return;
        case PairingPollStatus.slowDown:
          _pairingInterval += const Duration(seconds: 5);
          setState(() => _pairingStatus = 'Still waiting for approval…');
          final wait = result.retryAfter != null && result.retryAfter! > 0
              ? Duration(seconds: result.retryAfter!)
              : const Duration(seconds: 5);
          _schedulePairingPoll(gen, start, wait);
          return;
        case PairingPollStatus.accessDenied:
          _failPairing(
            gen,
            'The sign-in request was denied on the other device.',
          );
          return;
        case PairingPollStatus.expiredToken:
          _failPairing(gen, 'The code expired. Start again.');
          return;
        case PairingPollStatus.invalidGrant:
          _failPairing(
            gen,
            'This pairing request is no longer valid. Start again.',
          );
          return;
      }
    } catch (e) {
      if (!mounted || gen != _pairingGeneration) return;
      _pairingRetryAttempt++;
      var seconds = 2 * _pairingRetryAttempt;
      if (seconds > 10) seconds = 10;
      setState(() => _pairingStatus = 'Connection problem — retrying…');
      _schedulePairingPoll(gen, start, Duration(seconds: seconds));
    }
  }

  void _failPairing(int gen, String message) {
    if (!mounted || gen != _pairingGeneration) return;
    _pairingTimer?.cancel();
    _pairingGeneration++;
    setState(() {
      _pairingStarting = false;
      _pairingActive = false;
      _pairing = null;
      _pairingError = null;
      _pairingStatus = '';
      error = message;
    });
  }

  void _cancelPairing() {
    _pairingTimer?.cancel();
    _pairingGeneration++;
    if (!mounted) return;
    setState(() {
      _pairingStarting = false;
      _pairingActive = false;
      _pairing = null;
      _pairingError = null;
      _pairingStatus = '';
    });
  }

  Future<void> _copyPairingCode() async {
    final start = _pairing;
    if (start == null) return;
    await Clipboard.setData(ClipboardData(text: start.userCode));
    if (!mounted) return;
    ScaffoldMessenger.of(context)
        .showSnackBar(const SnackBar(content: Text('Pairing code copied')));
  }

  Future<void> _openPairingBrowser() async {
    final start = _pairing;
    if (start == null) return;
    var opened = false;
    final uri = Uri.tryParse(start.verificationUrl);
    if (uri != null) {
      try {
        opened = await launchUrl(uri, mode: LaunchMode.externalApplication);
      } catch (_) {
        opened = false;
      }
    }
    if (!opened && mounted) {
      setState(
        () => _pairingError =
            'Could not open the browser. Open ${start.verificationUri} and enter this code.',
      );
    }
  }

  Future<void> _checkOidc() async {
    final v = await ref.read(authProvider.notifier).checkOidcEnabled();
    if (mounted) setState(() => oidcEnabled = v);
  }

  Future<void> _checkDemoConfig() async {
    final demo = await ref.read(apiClientProvider).fetchDemoConfig();
    if (!mounted || !demo.enabled) return;
    setState(() {
      demoEnabled = true;
      demoEmail = demo.email;
      demoPassword = demo.password;
    });
  }

  Future<void> _login() async {
    setState(() {
      loading = true;
      error = null;
    });
    try {
      await ref
          .read(authProvider.notifier)
          .login(emailCtrl.text.trim(), passCtrl.text);
      if (!mounted) return;
      context.go('/');
    } on DioException catch (e) {
      final msg = e.response?.data is Map
          ? (e.response!.data['error']?.toString() ?? e.message)
          : e.message;
      setState(() => error = msg ?? 'Login failed');
    } catch (e) {
      setState(() => error = e.toString());
    } finally {
      if (mounted) setState(() => loading = false);
    }
  }

  Future<void> _oidc() async {
    if (_oidcBusy) return;
    final api = ref.read(apiClientProvider);
    final base = api.baseUrl;
    if (base == null || base.isEmpty) return;
    setState(() {
      _oidcBusy = true;
      error = null;
    });
    try {
      final String callbackUrl;
      try {
        callbackUrl = await FlutterWebAuth2.authenticate(
          url: oidcLoginUrl(base),
          callbackUrlScheme: oidcCallbackScheme,
        );
      } on PlatformException catch (e) {
        // `CANCELED` means the user dismissed the browser flow.
        if (e.code == 'CANCELED' || e.code == 'canceled') return;
        if (mounted) {
          setState(() => error = 'Sign-in failed. Please try again.');
        }
        return;
      }
      if (!mounted) return;
      final callback = parseOidcCallback(callbackUrl);
      if (callback == null) {
        setState(() => error = 'Sign-in failed. Please try again.');
        return;
      }
      if (callback.hasError) {
        setState(() => error = oidcErrorMessage(callback.error!));
        return;
      }
      if (!callback.isCode) {
        setState(() => error = 'Sign-in failed. Please try again.');
        return;
      }
      final session = await api.exchangeMobileAuthCode(callback.code!);
      if (!mounted) return;
      if (session == null || session.isEmpty) {
        setState(() => error = 'Sign-in failed. Please try again.');
        return;
      }
      await ref.read(authProvider.notifier).refreshMe();
      if (!mounted) return;
      if (ref.read(authProvider).authenticated) {
        context.go('/');
      } else {
        setState(() => error = 'Sign-in did not complete. Try again.');
      }
    } on DioException catch (e) {
      if (!mounted) return;
      final data = e.response?.data;
      final msg =
          data is Map ? (data['error']?.toString() ?? e.message) : e.message;
      setState(() => error = msg ?? 'Sign-in failed. Please try again.');
    } catch (_) {
      if (mounted) setState(() => error = 'Sign-in failed. Please try again.');
    } finally {
      if (mounted) setState(() => _oidcBusy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Scaffold(
      appBar: AppBar(
        title: const Text('Welcome back'),
        actions: [
          TextButton(
            onPressed: () => context.go('/onboarding'),
            child: const Text('Change server'),
          ),
        ],
      ),
      body: SingleChildScrollView(
        padding: const EdgeInsets.all(24),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Container(
              padding: const EdgeInsets.all(16),
              decoration: BoxDecoration(
                color: scheme.primaryContainer,
                borderRadius: BorderRadius.circular(16),
              ),
              child: Row(
                children: [
                  Icon(
                    Icons.soup_kitchen,
                    color: scheme.onPrimaryContainer,
                    size: 32,
                  ),
                  const SizedBox(width: 12),
                  Expanded(
                    child: Text(
                      'Sign in to RedChef',
                      style: Theme.of(context)
                          .textTheme
                          .titleLarge
                          ?.copyWith(fontWeight: FontWeight.w800),
                    ),
                  ),
                ],
              ),
            ),
            const SizedBox(height: 20),
            if (error != null)
              Container(
                padding: const EdgeInsets.all(12),
                decoration: BoxDecoration(
                  color: scheme.errorContainer,
                  borderRadius: BorderRadius.circular(12),
                ),
                child: Text(
                  error!,
                  style: TextStyle(color: scheme.onErrorContainer),
                ),
              ),
            if (error != null) const SizedBox(height: 12),
            TextField(
              controller: emailCtrl,
              keyboardType: TextInputType.emailAddress,
              decoration: const InputDecoration(
                labelText: 'Email',
                prefixIcon: Icon(Icons.mail_outline),
              ),
            ),
            const SizedBox(height: 12),
            TextField(
              controller: passCtrl,
              obscureText: true,
              decoration: const InputDecoration(
                labelText: 'Password',
                prefixIcon: Icon(Icons.lock_outline),
              ),
              onSubmitted: (_) => _login(),
            ),
            const SizedBox(height: 20),
            FilledButton(
              onPressed: loading ? null : _login,
              child: loading
                  ? const SizedBox(
                      height: 18,
                      width: 18,
                      child: CircularProgressIndicator(
                        strokeWidth: 2,
                        color: Colors.white,
                      ),
                    )
                  : const Text('Log in'),
            ),
            if (demoEnabled) ...[
              const SizedBox(height: 12),
              Card(
                margin: EdgeInsets.zero,
                child: Padding(
                  padding: const EdgeInsets.all(12),
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        'Shared demo account',
                        style: Theme.of(context)
                            .textTheme
                            .titleSmall
                            ?.copyWith(fontWeight: FontWeight.w700),
                      ),
                      if (demoEmail != null) ...[
                        const SizedBox(height: 4),
                        Text(
                          demoEmail!,
                          style: Theme.of(context).textTheme.bodySmall,
                        ),
                      ],
                      const SizedBox(height: 8),
                      SizedBox(
                        width: double.infinity,
                        child: FilledButton.tonal(
                          onPressed: loading
                              ? null
                              : () {
                                  setState(() => error = null);
                                  emailCtrl.text = demoEmail ?? '';
                                  passCtrl.text = demoPassword ?? '';
                                  _login();
                                },
                          child: const Text('Use demo account'),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ],
            Align(
              alignment: Alignment.centerRight,
              child: TextButton(
                onPressed: () => context.push('/forgot'),
                child: const Text('Forgot password?'),
              ),
            ),
            const SizedBox(height: 6),
            OutlinedButton(
              onPressed: () => context.go('/register'),
              child: const Text('Create account'),
            ),
            TextButton(
              onPressed: () => context.push('/reset'),
              child: const Text('Have a reset token? Reset password'),
            ),
            if (oidcEnabled) ...[
              const SizedBox(height: 16),
              const Row(
                children: [
                  Expanded(child: Divider()),
                  Padding(
                    padding: EdgeInsets.symmetric(horizontal: 12),
                    child: Text('or'),
                  ),
                  Expanded(child: Divider()),
                ],
              ),
              const SizedBox(height: 16),
              OutlinedButton.icon(
                onPressed: _oidcBusy ? null : _oidc,
                icon: _oidcBusy
                    ? const SizedBox(
                        height: 18,
                        width: 18,
                        child: CircularProgressIndicator(strokeWidth: 2),
                      )
                    : const Icon(Icons.shield_outlined),
                label: const Text('Continue with SSO'),
                style: OutlinedButton.styleFrom(
                  padding: const EdgeInsets.symmetric(vertical: 14),
                ),
              ),
              const SizedBox(height: 8),
            ],
            const SizedBox(height: 12),
            if (!_pairingActive)
              OutlinedButton.icon(
                onPressed: _pairingStarting ? null : _startPairing,
                icon: _pairingStarting
                    ? const SizedBox(
                        height: 18,
                        width: 18,
                        child: CircularProgressIndicator(strokeWidth: 2),
                      )
                    : const Icon(Icons.connected_tv_outlined),
                label: const Text('Sign in with code'),
                style: OutlinedButton.styleFrom(
                  padding: const EdgeInsets.symmetric(vertical: 14),
                ),
              ),
            if (_pairingActive && _pairing != null) ...[
              const SizedBox(height: 4),
              Card(
                margin: EdgeInsets.zero,
                child: Padding(
                  padding: const EdgeInsets.all(16),
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      Row(
                        children: [
                          Icon(
                            Icons.connected_tv_outlined,
                            color: scheme.primary,
                          ),
                          const SizedBox(width: 8),
                          Expanded(
                            child: Text(
                              'Pair this device',
                              style: Theme.of(context)
                                  .textTheme
                                  .titleMedium
                                  ?.copyWith(fontWeight: FontWeight.w800),
                            ),
                          ),
                        ],
                      ),
                      const SizedBox(height: 14),
                      Center(
                        child: Text(
                          _pairing!.groupedCode,
                          style: Theme.of(context)
                              .textTheme
                              .headlineMedium
                              ?.copyWith(
                                fontFamily: 'monospace',
                                fontWeight: FontWeight.w800,
                                letterSpacing: 4,
                              ),
                        ),
                      ),
                      const SizedBox(height: 12),
                      Text(
                        'On a signed-in phone or computer, open ${_pairing!.verificationUri} and enter this code.',
                        style: Theme.of(context).textTheme.bodySmall,
                      ),
                      const SizedBox(height: 10),
                      if (_pairingStatus.isNotEmpty)
                        Row(
                          children: [
                            const SizedBox(
                              height: 14,
                              width: 14,
                              child: CircularProgressIndicator(strokeWidth: 2),
                            ),
                            const SizedBox(width: 8),
                            Expanded(
                              child: Text(
                                _pairingStatus,
                                style: Theme.of(context).textTheme.bodySmall,
                              ),
                            ),
                          ],
                        ),
                      if (_pairingError != null) ...[
                        const SizedBox(height: 10),
                        Container(
                          padding: const EdgeInsets.all(10),
                          decoration: BoxDecoration(
                            color: scheme.errorContainer,
                            borderRadius: BorderRadius.circular(10),
                          ),
                          child: Text(
                            _pairingError!,
                            style: TextStyle(color: scheme.onErrorContainer),
                          ),
                        ),
                      ],
                      const SizedBox(height: 12),
                      Wrap(
                        spacing: 8,
                        runSpacing: 8,
                        alignment: WrapAlignment.center,
                        children: [
                          FilledButton.tonalIcon(
                            onPressed: _openPairingBrowser,
                            icon: const Icon(Icons.open_in_browser),
                            label: const Text('Open browser'),
                          ),
                          OutlinedButton.icon(
                            onPressed: _copyPairingCode,
                            icon: const Icon(Icons.copy),
                            label: const Text('Copy code'),
                          ),
                          TextButton(
                            onPressed: _cancelPairing,
                            child: const Text('Cancel'),
                          ),
                        ],
                      ),
                    ],
                  ),
                ),
              ),
              const SizedBox(height: 12),
            ],
            const SizedBox(height: 12),
            TextButton(
              onPressed: () => context.go('/'),
              child: const Text('Continue as guest'),
            ),
          ],
        ),
      ),
    );
  }
}
