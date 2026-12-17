/// Outcome of the OIDC flow.
///
/// A `null` result means the user cancelled.
class OidcResult {
  const OidcResult.success(this.token) : error = null;

  const OidcResult.failure(this.error) : token = null;

  /// Session token captured on success.
  final String? token;

  /// User-facing error message, set on failure.
  final String? error;

  bool get isSuccess => token != null && token!.isNotEmpty;
}

/// Callback scheme/host registered in AndroidManifest.xml for the system
/// browser (Custom Tab) redirect back into the app.
const String oidcCallbackScheme = 'redchef';
const String oidcCallbackHost = 'auth';

/// Builds the mobile OIDC login URL. `mobile=1` tells the server to hand the
/// result back through the app callback instead of setting a browser cookie.
String oidcLoginUrl(String baseUrl) {
  var base = baseUrl.trim();
  if (base.endsWith('/')) {
    base = base.substring(0, base.length - 1);
  }
  return '$base/api/auth/oidc/login?mobile=1';
}

/// Parsed result of the `redchef://auth` callback.
class OidcCallback {
  const OidcCallback.code(this.code) : error = null;
  const OidcCallback.error(this.error) : code = null;

  final String? code;
  final String? error;

  bool get hasError => error != null && error!.isNotEmpty;
  bool get isCode => code != null && code!.isNotEmpty;
}

/// Parses the callback URL returned by the system browser auth flow.
///
/// Returns `null` when the URL is malformed, belongs to another scheme/host,
/// or carries neither an `error` nor a `code` query parameter.
OidcCallback? parseOidcCallback(String callbackUrl) {
  final uri = Uri.tryParse(callbackUrl.trim());
  if (uri == null) return null;
  if (uri.scheme.toLowerCase() != oidcCallbackScheme) return null;
  if (uri.host.toLowerCase() != oidcCallbackHost) return null;
  final error = uri.queryParameters['error'];
  if (error != null && error.isNotEmpty) {
    return OidcCallback.error(error);
  }
  final code = uri.queryParameters['code'];
  if (code != null && code.isNotEmpty) {
    return OidcCallback.code(code);
  }
  return null;
}

int _effectivePort(Uri uri) {
  if (uri.hasPort) return uri.port;
  switch (uri.scheme.toLowerCase()) {
    case 'http':
      return 80;
    case 'https':
      return 443;
    default:
      return 0;
  }
}

/// Whether [url] has the same origin (scheme, host and port) as [baseUrl].
///
/// Malformed or relative URLs return `false` instead of throwing.
bool isSameOrigin(String url, String baseUrl) {
  final Uri? parsedUrl;
  final Uri? parsedBase;
  try {
    parsedUrl = Uri.tryParse(url.trim());
    parsedBase = Uri.tryParse(baseUrl.trim());
  } catch (_) {
    return false;
  }
  if (parsedUrl == null || parsedBase == null) return false;
  if (parsedUrl.scheme.isEmpty || parsedBase.scheme.isEmpty) return false;
  if (parsedUrl.host.isEmpty || parsedBase.host.isEmpty) return false;
  if (parsedUrl.scheme.toLowerCase() != parsedBase.scheme.toLowerCase()) {
    return false;
  }
  if (parsedUrl.host.toLowerCase() != parsedBase.host.toLowerCase()) {
    return false;
  }
  return _effectivePort(parsedUrl) == _effectivePort(parsedBase);
}

/// Returns the server's OIDC error code from a redirect URL (`/?error=…`).
///
/// Only same-origin URLs are considered, so an identity provider cannot spoof
/// an error redirect. Returns `null` when the URL is not a server redirect or
/// has no `error` query parameter.
String? oidcErrorCodeFromUrl(String url, String baseUrl) {
  if (!isSameOrigin(url, baseUrl)) return null;
  final uri = Uri.tryParse(url);
  if (uri == null) return null;
  final code = uri.queryParameters['error'];
  if (code == null || code.isEmpty) return null;
  return code;
}

/// Maps a server OIDC error code to a clear, user-facing message.
String oidcErrorMessage(String code) {
  switch (code) {
    case 'oidc_expired':
      return 'Your sign-in session expired. Please try again.';
    case 'oidc_state':
    case 'oidc_nonce':
      return 'The security check failed. Please sign in again.';
    case 'oidc_provider':
      return 'The identity provider returned an error. Please try again.';
    case 'oidc_exchange':
      return 'Could not complete sign-in with the identity provider. Please try again.';
    case 'oidc_verify':
      return 'Could not verify the sign-in response. Please try again.';
    case 'oidc_token':
      return 'Could not obtain a token from the identity provider. Please try again.';
    case 'oidc_claims':
      return 'The identity provider returned an invalid response. Please try again.';
    case 'oidc_email':
      return 'Your identity provider did not share a verified email address.';
    case 'oidc_user':
      return 'Could not find or create your account. Contact your administrator.';
    case 'oidc_session':
      return 'Session creation failed. Please try again.';
    case 'oidc_handoff':
      return 'Could not hand sign-in back to the app. Please try again.';
    default:
      return 'Sign-in failed. Please try again.';
  }
}
