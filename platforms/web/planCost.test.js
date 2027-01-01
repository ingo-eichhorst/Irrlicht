// The cost of a session on a subscription (#2369): which of the daemon's two
// figures is shown, and what its tooltip says. The cases are
// snapshots/planCostCases.json, which platforms/macos/Tests/PlanCostTests.swift
// reads too, so neither client can be changed alone.
import { describe, expect, test } from 'vitest';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
// irrlicht.js first: it is the page's entry (see quotaBalance.test.js).
import { costCellDisplay } from './irrlicht.js';
import { PLAN_COST_TEXT, parsePlanPrice, sessionCost, totalCost } from './planCost.js';
import { planAccountLabel } from './quotaChips.js';
import { WEB_DIR } from './shippedFiles.testutil.js';
import table from './snapshots/planCostCases.json';

describe('the shared cases', () => {
  test.each(table.sessions)('session: $name', (c) => {
    expect(sessionCost(c.api_usd, c.plan_usage ?? undefined, c.basis))
      .toEqual({ usd: c.usd, isShare: c.is_share, note: c.note });
    if (c.is_share) {
      expect(costCellDisplay({ estimated_cost_usd: c.api_usd }, 'cost', c.plan_usage, c.basis).text).toBe(c.text);
    }
  });

  test.each(table.totals)('total: $name', (c) => {
    expect(totalCost(c.api_usd, c.plan_usd ?? undefined, c.basis))
      .toEqual({ usd: c.usd, isShare: c.is_share, note: c.note });
  });

  test.each(table.prices)('price "$text"', (c) => {
    expect(parsePlanPrice(c.text)).toBe(c.usd === 'invalid' ? NaN : c.usd);
  });

  test.each(table.accounts)('account $label', (c) => {
    expect(planAccountLabel(c)).toBe(c.label);
  });

  test('Settings uses the shared words', () => {
    const { title, plan, api, hint, placeholder, ...lines } = table.texts;
    expect(PLAN_COST_TEXT).toEqual(lines);
    const html = readFileSync(join(WEB_DIR, 'index.html'), 'utf8');
    for (const text of [`>${title}<`, `>${hint}<`, `<option value="plan">${plan}<`, `<option value="api">${api}<`]) {
      expect(html).toContain(text);
    }
    expect(readFileSync(join(WEB_DIR, 'planCost.js'), 'utf8')).toContain(`'${placeholder}'`);
  });
});

describe('the row figure', () => {
  const metrics = { estimated_cost_usd: 12.34 };
  const shown = (usd) => costCellDisplay(metrics, 'cost', { cost_usd: usd }, 'plan').text;

  test('a share of 0 and a share below a cent are still shown', () => {
    expect([shown(0), shown(0.004), shown(1)]).toEqual(['$0.00', '<$0.01', '$1.00']);
  });

  test('CO2 mode ignores the setting', () => {
    expect(costCellDisplay({ ...metrics, estimated_co2_grams: 30 }, 'co2', { cost_usd: 1 }, 'plan').text).toBe('30.0g CO2e');
  });
});
