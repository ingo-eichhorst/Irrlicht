// Runs quotaChips.js with one line changed, for the suites that hold its rules to a
// table of cases (quotaBalance.test.js, quotaResets.test.js).
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
// irrlicht.js first, as in those suites: the two modules import each other.
import * as dashboard from './irrlicht.js';
import { WEB_DIR } from './shippedFiles.testutil.js';

export const quotaChipsSource = () => readFileSync(join(WEB_DIR, 'quotaChips.js'), 'utf8');

export function mutate(source, from, to) {
  if (source.split(from).length !== 2) {
    throw new Error('stale mutation: quotaChips.js does not contain exactly once ' + JSON.stringify(from));
  }
  return source.replace(from, () => to);
}

// quotaChips.js evaluated from `source` rather than from disk. Its one import
// is replaced by arguments, so a mutant never touches the working tree.
export function loadQuotaChips(source) {
  const imports = /^import \{([^}]*)\} from '\.\/irrlicht\.js';\n/.exec(source);
  if (!imports) throw new Error('fail-loud: quotaChips.js no longer starts with its import from irrlicht.js');
  const names = imports[1].split(',').map((n) => n.trim()).filter(Boolean);
  const body = source.slice(imports[0].length).replace(/^export /gm, '');
  if (/^\s*(import|export)\b/m.test(body)) throw new Error('fail-loud: quotaChips.js has an import or export this loader does not handle');
  const exported = '{ bucketChips, quotaTooltip, balanceBodyLines, buildQuotaChipDOM, buildOverflowChipDOM }';
  return new Function(...names, body + '\nreturn ' + exported + ';')(...names.map((n) => {
    if (!(n in dashboard)) throw new Error('fail-loud: irrlicht.js exports no ' + n);
    return dashboard[n];
  }));
}
