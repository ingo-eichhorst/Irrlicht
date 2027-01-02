// The cost of a session on a subscription (#2369): its share of the plan's
// monthly price, or its API token price. The daemon works out the shares; this
// file only chooses between two figures it sent and says which one is shown.
//
// platforms/macos/Irrlicht/Models/PlanCost.swift says the same in the app. Both
// are held to snapshots/planCostCases.json, by planCost.test.js here and by
// PlanCostTests.swift there.

// The setting's two values, stored as `subscriptionCostBasis`.
export const PLAN_BASIS = 'plan';
export const API_BASIS = 'api';
// The history charts that measure USD, and so follow the setting.
export const COST_CHARTS = new Set(['cost', 'models', 'providers', 'yield']);

const PLAN_PRICES_PATH = '/api/v1/plan-prices';

export const PLAN_COST_TEXT = {
  noAccounts: 'No subscription account is known yet. A price can be entered once an agent has reported how much of a signed-in account is used.',
  unavailable: 'Plan prices could not be read from the Irrlicht daemon.',
  invalid: 'Not saved: enter an amount above 0, such as 100 or 99.50.',
  refused: 'Not saved: plan prices can only be changed on the computer that runs Irrlicht.',
  failed: 'Not saved: the Irrlicht daemon did not accept the price.',
};

// An amount in a note, and a share's figure.
export function planAmount(usd) {
  return usd > 0 && usd < 0.01 ? '<$0.01' : '$' + usd.toFixed(2);
}

// The figure for one session: its API token price, or its share where the
// daemon sent a priced one and the setting asks for it. `note` is the tooltip.
// `cost_usd` is the whole figure: the share plus `uncovered_usd`, the API token
// cost of the time without a share.
export function sessionCost(apiUSD, planUsage, basis) {
  const api = apiUSD || 0;
  const share = planUsage?.cost_usd;
  const hasShare = typeof share === 'number';
  const what = 'Share of the plan price, an estimate' + (planUsage?.uncovered_usd > 0
    ? ', plus ' + planAmount(planUsage.uncovered_usd) + ' at the API token price for the time without a share' : '');
  if (basis === API_BASIS) {
    return {
      usd: api, isShare: false,
      note: 'API token price.' + (hasShare ? ' ' + what + ': ' + planAmount(share) + '.' : ''),
    };
  }
  if (hasShare) {
    return {
      usd: share, isShare: true,
      note: what + '. API token price: ' + planAmount(api) + '.',
    };
  }
  return {
    usd: api, isShare: false,
    note: 'API token price. ' + (planUsage
      ? 'No plan price is entered for this account.'
      : 'No share of a plan is recorded for this session.'),
  };
}

// The figure for a total over several sessions: a project, or a history chart.
// The daemon sends no `planUSD` without a plan price, and one equal to `apiUSD`
// when no session in the total has a share. Two sums of the same amounts may
// differ in the last digits, hence the tolerance.
export function totalCost(apiUSD, planUSD, basis) {
  const api = apiUSD || 0;
  const hasShare = typeof planUSD === 'number' && Math.abs(planUSD - api) > 1e-6;
  if (basis === API_BASIS) {
    return {
      usd: api, isShare: false,
      note: 'API token price.' + (hasShare
        ? ' With subscription sessions at their share of the plan price, an estimate: ' + planAmount(planUSD) + '.' : ''),
    };
  }
  if (hasShare) {
    return {
      usd: planUSD, isShare: true,
      note: 'Subscription sessions at their share of the plan price, an estimate. API token price: ' + planAmount(api)
        + '. Time without a share counts at the API token price.',
    };
  }
  return { usd: api, isShare: false, note: 'API token price. There is no share of a plan price to show.' };
}

// A price as typed: null for an empty field, which removes the price, and NaN
// for anything that is not an amount above 0. Both decimal signs are read, but
// no thousands separator: "1,000" could mean either 1 or 1000.
export function parsePlanPrice(text) {
  const t = text.trim().replace(/^\$\s*/, '');
  if (t === '') return null;
  if (!/^\d+([.,]\d{1,2})?$/.test(t)) return NaN;
  const usd = Number(t.replace(',', '.'));
  return usd > 0 ? usd : NaN;
}

// --- The price fields in Settings ---

// Lists the accounts the daemon knows, one price field each. The labels come
// from the caller, which owns the provider names.
export async function refreshPlanPrices(host, accountLabel, onSaved) {
  const list = await requestPlanPrices({});
  host.replaceChildren();
  if (!list.accounts) {
    host.append(planPriceLine(PLAN_COST_TEXT.unavailable));
    return;
  }
  if (list.accounts.length === 0) host.append(planPriceLine(PLAN_COST_TEXT.noAccounts));
  for (const account of list.accounts) host.append(planPriceRow(account, accountLabel(account), onSaved));
}

// One GET or PUT: the daemon's list, or the status that says why there is none.
function requestPlanPrices(init) {
  return fetch(PLAN_PRICES_PATH, init)
    .then(async (r) => (r.ok ? { accounts: (await r.json()).accounts } : { status: r.status }))
    .catch(() => ({ status: 0 }));
}

function planPriceLine(text) {
  const line = document.createElement('div');
  line.className = 'provider-empty';
  line.textContent = text;
  return line;
}

const priceText = (usd) => (typeof usd === 'number' ? String(usd) : '');

function planPriceRow(account, label, onSaved) {
  const row = document.createElement('label');
  row.className = 'provider-row plan-price-row';
  const name = document.createElement('span');
  name.className = 'provider-name';
  name.textContent = label;
  const input = document.createElement('input');
  input.type = 'text';
  input.inputMode = 'decimal';
  input.className = 'settings-text-input';
  input.placeholder = '$ per month';
  input.autocomplete = 'off';
  input.value = priceText(account.monthly_usd);
  const problem = planPriceLine('');
  problem.hidden = true;
  input.addEventListener('change', () => {
    savePlanPrice(account, input.value).then((refused) => {
      problem.textContent = refused;
      problem.hidden = refused === '';
      if (refused === '') onSaved();
    });
  });
  row.append(name, input, problem);
  return row;
}

// Sends one price. Resolves to '' when it was saved, else to what to tell the
// user.
async function savePlanPrice(account, text) {
  const usd = parsePlanPrice(text);
  if (Number.isNaN(usd)) return PLAN_COST_TEXT.invalid;
  const answer = await requestPlanPrices({
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ provider: account.provider, account_ref: account.account_ref, monthly_usd: usd }),
  });
  if (answer.accounts) return '';
  return answer.status === 403 ? PLAN_COST_TEXT.refused : PLAN_COST_TEXT.failed;
}
