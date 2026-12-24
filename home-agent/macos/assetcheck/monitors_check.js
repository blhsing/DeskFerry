// Checks the pure helpers of assets/monitors.js; run by assetcheck.TestMonitorHelpers.
const M = require(process.argv[2]);
const assert = require('assert');
const work = [{ id: 'W1', x: 0, y: 0, width: 2880, height: 1800, primary: true }, { id: 'W2', x: 1, y: -2160, width: 3840, height: 2160 }];
assert.deepStrictEqual(M.monitorFrameRect(work, 'all', 'W1', 3841, 3960), { x: 0, y: 2160, w: 2880, h: 1800 });
assert.deepStrictEqual(M.monitorFrameRect(work, 'all', 'w2', 3841, 3960), { x: 1, y: 0, w: 3840, h: 2160 });
assert.deepStrictEqual(M.monitorFrameRect(work, 'W2', 'W1', 3840, 2160), { x: 0, y: 0, w: 3840, h: 2160 });
const dst = M.fitRect(2880, 1800, 1920, 1080);
assert.deepStrictEqual(dst, { x: 96, y: 0, w: 1728, h: 1080 });
assert.deepStrictEqual(M.mapToMonitor(96, 0, dst, { x: 0, y: 2160, w: 2880, h: 1800 }), { x: 0, y: 2160 });
assert.deepStrictEqual(M.mapToMonitor(10, 500, dst, { x: 0, y: 2160, w: 2880, h: 1800 }).x, 0);
const screens = M.orderedScreens([{ label: 'Side', left: 1920, top: 0, width: 1920, height: 1080 }, { label: 'Built-in', left: 0, top: 0, width: 1512, height: 982, isPrimary: true }]);
assert.strictEqual(screens[0].label, 'Built-in');
assert.deepStrictEqual(M.defaultScreenMap(screens, work, 'all'), ['W1', 'W2']);
assert.deepStrictEqual(M.defaultScreenMap(screens.slice(0, 1), work, 'W2'), ['W2']);
const saved = { [M.screenKey(screens[1])]: '', [M.screenKey(screens[0])]: 'W9' };
assert.deepStrictEqual(M.resolveScreenMap(screens, work, 'all', saved), ['W1', '']);
assert.deepStrictEqual(M.matchTargets([{ width: 1512, height: 982, devicePixelRatio: 2 }, { width: 2560, height: 1440, devicePixelRatio: 1 }], work, ['W1', 'w2'], 2),
  [{ display: 'W1', width: 3024, height: 1964 }, { display: 'W2', width: 2560, height: 1440 }]);
assert.deepStrictEqual(M.matchTargets(screens, work, ['all', ''], 1), []);
assert.deepStrictEqual(M.matchTargets(screens, work, ['W1', 'W1'], 1), [{ display: 'W1', width: 1512, height: 982 }]);
assert.deepStrictEqual(M.matchTargets([{ width: 1512, height: 982 }], work.slice(0, 1), ['all'], 2), [{ display: 'W1', width: 3024, height: 1964 }]);
assert.deepStrictEqual(M.barStart(1920, 400, 12), { x: 760, y: 12 });
(async () => {
  // One Work PC monitor chosen in Display: plain full screen on this screen,
  // no monitor windows, even with several screens.
  const calls = [];
  const fakeDoc = { getElementById: () => null, querySelector: () => null, body: { classList: { toggle() {} } } };
  const fakeWin = {
    addEventListener() {}, localStorage: { getItem: () => null },
    getScreenDetails: async () => ({ screens: [{ left: 0, top: 0, width: 1920, height: 1080, isPrimary: true }, { left: 1920, top: 0, width: 1920, height: 1080 }] }),
    open: () => { calls.push('open'); return {}; },
  };
  let shared = 'W2', matched = null;
  const fakeApi = {
    displays: () => work, shared: () => shared, setDisplay: id => { shared = id; }, render() {}, notice() {},
    destination: () => 'Home', fullscreenElement: () => null,
    enterFullscreen: async () => { calls.push('plain'); }, exitFullscreen: async () => {},
    matchResolution: () => true, setMatch: targets => { matched = targets; },
  };
  const manager = M.createMonitorManager(fakeApi, fakeDoc, fakeWin);
  await manager.toggleFullscreen();
  assert.deepStrictEqual(calls, ['plain']);
  assert.strictEqual(manager.isMapped(), false);
  calls.length = 0; shared = 'all';
  await manager.toggleFullscreen();
  assert.deepStrictEqual(calls, ['open', 'open']);
  assert.strictEqual(manager.isMapped(), true);
  assert.deepStrictEqual(matched, [{ display: 'W1', width: 1920, height: 1080 }, { display: 'W2', width: 1920, height: 1080 }]);
  manager.exitMapped();
  assert.deepStrictEqual(matched, []);
  // Plain full screen asks for this screen's size and gives it back.
  shared = 'W2'; fakeWin.screen = { width: 1512, height: 982 }; fakeWin.devicePixelRatio = 2;
  manager.setPlainFullscreen(true);
  assert.deepStrictEqual(matched, [{ display: 'W2', width: 3024, height: 1964 }]);
  manager.setPlainFullscreen(false);
  assert.deepStrictEqual(matched, []);
  console.log('monitors.js helpers ok');
})().catch(error => { console.error(error); process.exit(1); });
