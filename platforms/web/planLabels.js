// The names of plans, providers and accounts, for the quota chips, the plan price
// list and the chart Plans. This module imports nothing, because historyTab.js
// reads it: an import that leads to irrlicht.js would run that page before the
// history tab's own state exists.

const PRODUCT_LABELS = {
  claude_team: 'Claude Team',
  claude_max: 'Claude Max',
  claude_pro: 'Claude Pro',
  claude_enterprise: 'Claude Enterprise',
  'mistral-vibe': 'Mistral Vibe',
};
export function productLabel(product) {
  if (!product) return null;
  if (PRODUCT_LABELS[product]) return PRODUCT_LABELS[product];
  return product.split('_').filter(Boolean)
    .map(w => w.charAt(0).toUpperCase() + w.slice(1)).join(' ');
}

// Providers whose name is not their capitalised key. Mirrors
// RateLimitInfo.providerDisplayName in Swift. A Map, so a key such as
// "constructor" finds nothing.
const PROVIDER_NAMES = new Map([
  ['deepseek', 'DeepSeek'],
  ['github-copilot', 'GitHub Copilot'],
  ['kimi', 'Kimi Code'],
  ['minimax', 'MiniMax'],
  ['openrouter', 'OpenRouter'],
]);
// The provider's name, for a chip or row with no tier label: its own spelling
// where PROVIDER_NAMES has one, else the capitalised key.
export function providerFallbackLabel(providerKey) {
  return PROVIDER_NAMES.get(providerKey) || providerKey.charAt(0).toUpperCase() + providerKey.slice(1);
}

// "API key #<last 6 of the quota id>". The id is the daemon's own salted
// fingerprint, so it is written with a '#' and never as "…abcd": that is how
// a provider's own dashboard masks a key, and these are not its characters.
function keyQuotaLabel(keyQuotaId) {
  return 'API key #' + keyQuotaId.slice(-6);
}

// "Account …<last 4 of ref>", or "Account unconfirmed" (#2095 D2). A chip for
// one API key names no account: the daemon knows the key, not who owns it
// (#2009).
export function accountSuffix(chip) {
  if (chip.keyQuotaId) return keyQuotaLabel(chip.keyQuotaId);
  return chip.accountRef ? 'Account …' + chip.accountRef.slice(-4) : 'Account unconfirmed';
}

// An account in the plan price list (#2369): provider, plan, account. Mirrors
// PlanCost.accountLabel in Swift.
export function planAccountLabel(account) {
  const provider = account.provider === 'openai' ? 'OpenAI' : providerFallbackLabel(account.provider);
  return [provider, productLabel(account.product), accountSuffix({ accountRef: account.account_ref })]
    .filter(Boolean).join(' · ');
}
