export const en = {
  'app.connecting': 'Connecting to the controller…',
  'app.controller': 'Controller {version} · {platform} · {mode}',
  'app.controllerUnavailable': 'Controller unavailable',
  'app.language': 'Language',
  'app.tagline': 'Routing & Proxy Studio',

  'common.refresh': 'Refresh',
  'common.empty': '—',
  'common.close': 'Close',
  'common.copy': 'Copy',
  'common.copied': 'Copied',
  'common.dismiss': 'Dismiss',
  'common.notifications': 'Notifications',
  'common.loading': 'Loading…',

  'theme.switchToLight': 'Switch to light theme',
  'theme.switchToDark': 'Switch to dark theme',

  'nav.main': 'Main navigation',
  'nav.breadcrumbs': 'Breadcrumb',

  'errors.title': 'Request failed',
  'errors.DESKTOP_CONTROLLER_UNAVAILABLE': 'The desktop controller is not available.',
  'errors.DESKTOP_RUNTIME_REQUIRED': 'This page needs the EgressLab desktop app.',
  'errors.CONTROLLER_UNREACHABLE': 'Cannot reach the local controller at 127.0.0.1:8787.',
  'errors.RUNTIME_STATE_UNAVAILABLE': 'The saved runtime configuration could not be read.',
  'errors.IPC_OPERATION_DENIED': 'This operation is not available in the desktop app.',
  'errors.IPC_REPLY_TOO_LARGE': 'The reply is too large for the desktop app.',
  'errors.INVALID_RESPONSE': 'The controller sent a reply in an unexpected shape.',
  'errors.UNKNOWN_ERROR': 'Unexpected error.',

  'runtimes.title': 'Runtimes',
  'runtimes.description':
    'The runtimes this controller trusts and the profiles bound to them, as saved. This is configuration, not whether a runtime or its helper is running.',
  'runtimes.loadFailed': 'Could not read the runtime configuration',
  'runtimes.loading': 'Reading the runtime configuration…',

  'runtimes.trusted.title': 'Trusted runtimes',
  'runtimes.trusted.empty': 'No runtime is trusted yet. The lab CLI’s trust-runtime adds one.',
  'runtimes.trusted.provider': 'Provider',
  'runtimes.trusted.target': 'Target',
  'runtimes.trusted.id': 'Runtime ID',
  'runtimes.trusted.helperKey': 'Helper key',
  'runtimes.trusted.trustedAt': 'Trusted',

  'runtimes.bindings.title': 'Profile bindings',
  'runtimes.bindings.note': 'A lab namespace and helper epoch hold only while that helper runs.',
  'runtimes.bindings.empty': 'No profile is bound to a runtime.',
  'runtimes.bindings.namesUnavailable': 'Profile names unavailable',
  'runtimes.bindings.profile': 'Profile',
  'runtimes.bindings.runtime': 'Runtime',
  'runtimes.bindings.namespace': 'Lab namespace',
  'runtimes.bindings.helperEpoch': 'Helper epoch',
  'runtimes.bindings.updatedAt': 'Updated'
};

export type MessageKey = keyof typeof en;
