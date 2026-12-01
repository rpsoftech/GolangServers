'use strict';
// Help link for the top bar. The docs live on GitHub only (the hub binary does not embed them),
// so this is a constant URL to the operator guide; the guide links on to the runbook.
const HELP_BASE = 'https://github.com/rpsoftech/GolangServers/blob/main/docs/knowledge-base/';
const HELP_URL = HELP_BASE + 'pm2go-operator-guide.md';
const HELP_RUNBOOK_URL = HELP_BASE + 'pm2go-runbook.md';

// helpLink builds the link; it opens in a new tab so the dashboard state is kept.
function helpLink() {
  return h('a', {
    href: HELP_URL, target: '_blank', rel: 'noopener noreferrer', class: 'help-link',
    title: 'Operator guide and troubleshooting runbook (opens GitHub in a new tab)',
  }, 'Help');
}

if (typeof module !== 'undefined' && module.exports) module.exports = { HELP_URL, HELP_RUNBOOK_URL, helpLink };
