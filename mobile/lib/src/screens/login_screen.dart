import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_web_auth_2/flutter_web_auth_2.dart';
import 'package:go_router/go_router.dart';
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

  @override
  void initState() {
    super.initState();
    _checkOidc();
    _checkDemoConfig();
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
    setState(() { loading = true; error = null; });
    try {
      await ref.read(authProvider.notifier).login(emailCtrl.text.trim(), passCtrl.text);
      if (!mounted) return;
      context.go('/');
    } on DioException catch (e) {
      final msg = e.response?.data is Map ? (e.response!.data['error']?.toString() ?? e.message) : e.message;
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
        if (mounted) setState(() => error = 'Sign-in failed. Please try again.');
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
      final msg = data is Map ? (data['error']?.toString() ?? e.message) : e.message;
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
          TextButton(onPressed: () => context.go('/onboarding'), child: const Text('Change server')),
        ],
      ),
      body: SingleChildScrollView(
        padding: const EdgeInsets.all(24),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Container(
              padding: const EdgeInsets.all(16),
              decoration: BoxDecoration(color: scheme.primaryContainer, borderRadius: BorderRadius.circular(16)),
              child: Row(children: [
                Icon(Icons.soup_kitchen, color: scheme.onPrimaryContainer, size: 32),
                const SizedBox(width: 12),
                Expanded(child: Text('Sign in to RedChef', style: Theme.of(context).textTheme.titleLarge?.copyWith(fontWeight: FontWeight.w800))),
              ]),
            ),
            const SizedBox(height: 20),
            if (error != null)
              Container(
                padding: const EdgeInsets.all(12),
                decoration: BoxDecoration(color: scheme.errorContainer, borderRadius: BorderRadius.circular(12)),
                child: Text(error!, style: TextStyle(color: scheme.onErrorContainer)),
              ),
            if (error != null) const SizedBox(height: 12),
            TextField(
              controller: emailCtrl,
              keyboardType: TextInputType.emailAddress,
              decoration: const InputDecoration(labelText: 'Email', prefixIcon: Icon(Icons.mail_outline)),
            ),
            const SizedBox(height: 12),
            TextField(
              controller: passCtrl,
              obscureText: true,
              decoration: const InputDecoration(labelText: 'Password', prefixIcon: Icon(Icons.lock_outline)),
              onSubmitted: (_) => _login(),
            ),
            const SizedBox(height: 20),
            FilledButton(
              onPressed: loading ? null : _login,
              child: loading ? const SizedBox(height: 18, width: 18, child: CircularProgressIndicator(strokeWidth: 2, color: Colors.white)) : const Text('Log in'),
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
                      Text('Shared demo account', style: Theme.of(context).textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700)),
                      if (demoEmail != null) ...[
                        const SizedBox(height: 4),
                        Text(demoEmail!, style: Theme.of(context).textTheme.bodySmall),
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
            Align(alignment: Alignment.centerRight, child: TextButton(onPressed: () => context.push('/forgot'), child: const Text('Forgot password?'))),
            const SizedBox(height: 6),
            OutlinedButton(onPressed: () => context.go('/register'), child: const Text('Create account')),
            TextButton(onPressed: () => context.push('/reset'), child: const Text('Have a reset token? Reset password')),
            if (oidcEnabled) ...[
              const SizedBox(height: 16),
              const Row(children: [Expanded(child: Divider()), Padding(padding: EdgeInsets.symmetric(horizontal: 12), child: Text('or')), Expanded(child: Divider())]),
              const SizedBox(height: 16),
              OutlinedButton.icon(
                onPressed: _oidcBusy ? null : _oidc,
                icon: _oidcBusy
                    ? const SizedBox(height: 18, width: 18, child: CircularProgressIndicator(strokeWidth: 2))
                    : const Icon(Icons.shield_outlined),
                label: const Text('Continue with SSO'),
                style: OutlinedButton.styleFrom(padding: const EdgeInsets.symmetric(vertical: 14)),
              ),
              const SizedBox(height: 8),
            ],
            const SizedBox(height: 12),
            TextButton(onPressed: () => context.go('/'), child: const Text('Continue as guest')),
          ],
        ),
      ),
    );
  }
}
