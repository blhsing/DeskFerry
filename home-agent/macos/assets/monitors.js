'use strict';

// Several Work PC monitors in the macOS viewer. The session keeps sharing
// every monitor as one picture on the viewer page's canvas; monitor windows
// (pages at "monitor?id=…", opened by the viewer) draw their monitor's part
// of that canvas and send input through the viewer, so there is one stream,
// one sound and one clipboard whatever the windows.
//
// - Split monitors: one window per Work PC monitor.
// - Full screen: with the Window Management API (Chrome, Edge) and several
//   screens, each screen shows the Work PC monitor chosen for it in
//   Monitors…; otherwise the viewer page itself goes full screen. Either
//   way the toolbar becomes a floating bar that can be dragged.

(function (root) {
  // ------------------------------------------------------------- helpers

  // monitorFrameRect is the part of a width x height frame that Work PC
  // monitor id fills, when the frame shows every monitor's bounding box
  // (shared "all"); otherwise, or for "all", the whole frame.
  function monitorFrameRect(displays, shared, id, width, height) {
    const whole = { x: 0, y: 0, w: width, h: height };
    if (!id || id === 'all' || (shared && shared !== 'all') || !Array.isArray(displays) || !displays.length) return whole;
    let minX = Infinity, minY = Infinity;
    for (const d of displays) { minX = Math.min(minX, Number(d.x) || 0); minY = Math.min(minY, Number(d.y) || 0); }
    const found = displays.find(d => String(d.id).toLowerCase() === String(id).toLowerCase());
    if (!found) return whole;
    const x = Math.max(0, (Number(found.x) || 0) - minX), y = Math.max(0, (Number(found.y) || 0) - minY);
    const w = Math.min(Number(found.width) || 0, width - x), h = Math.min(Number(found.height) || 0, height - y);
    return w > 0 && h > 0 ? { x, y, w, h } : whole;
  }

  // fitRect centres a srcW x srcH picture, scaled to fit boxW x boxH.
  function fitRect(srcW, srcH, boxW, boxH) {
    if (!(srcW > 0 && srcH > 0 && boxW > 0 && boxH > 0)) return { x: 0, y: 0, w: 0, h: 0 };
    const scale = Math.min(boxW / srcW, boxH / srcH);
    const w = Math.max(1, Math.round(srcW * scale)), h = Math.max(1, Math.round(srcH * scale));
    return { x: Math.floor((boxW - w) / 2), y: Math.floor((boxH - h) / 2), w, h };
  }

  // mapToMonitor maps a point drawn in dst to the frame pixel of src there,
  // clamped to src.
  function mapToMonitor(px, py, dst, src) {
    if (!(dst.w > 0 && dst.h > 0 && src.w > 0 && src.h > 0)) return null;
    const x = src.x + Math.floor((px - dst.x) * src.w / dst.w);
    const y = src.y + Math.floor((py - dst.y) * src.h / dst.h);
    return { x: Math.max(src.x, Math.min(src.x + src.w - 1, x)), y: Math.max(src.y, Math.min(src.y + src.h - 1, y)) };
  }

  // screenKey names one of this Mac's screens across sessions.
  function screenKey(screen) {
    return (screen.label ? screen.label + '@' : '') + (screen.left || 0) + ',' + (screen.top || 0) + ':' + (screen.width || 0) + 'x' + (screen.height || 0);
  }

  // orderedScreens puts the main screen first, then left to right.
  function orderedScreens(screens) {
    return [...screens].sort((a, b) => (b.isPrimary === true) - (a.isPrimary === true) || (a.left || 0) - (b.left || 0) || (a.top || 0) - (b.top || 0));
  }

  // defaultScreenMap pairs this Mac's screens (ordered) with the Work PC's
  // monitors (main first): one each, extra screens show nothing; a single
  // screen shows current (what the viewer shows now).
  function defaultScreenMap(screens, displays, current) {
    const map = screens.map(() => '');
    if (!screens.length) return map;
    if (screens.length === 1 || !displays || displays.length < 2) { map[0] = current || 'all'; return map; }
    screens.forEach((screen, index) => { if (index < displays.length) map[index] = String(displays[index].id); });
    return map;
  }

  // resolveScreenMap applies saved choices ({screenKey: id}); choices for a
  // Work PC monitor no longer attached fall back to the default.
  function resolveScreenMap(screens, displays, current, saved) {
    const map = defaultScreenMap(screens, displays, current);
    if (!saved) return map;
    const known = id => id === '' || id === 'all' || (displays || []).some(d => String(d.id).toLowerCase() === String(id).toLowerCase());
    screens.forEach((screen, index) => {
      const choice = saved[screenKey(screen)];
      if (typeof choice === 'string' && known(choice)) map[index] = choice;
    });
    return map;
  }

  // matchTargets pairs each Work PC monitor shown full screen with the size,
  // in physical pixels, of the screen showing it. A screen showing several is
  // left out, and the first one showing a monitor decides.
  function matchTargets(screens, displays, map, ratio) {
    const targets = [], taken = new Set();
    screens.forEach((screen, index) => {
      let id = map[index];
      if (id === 'all' && displays && displays.length === 1) id = String(displays[0].id);
      const display = (displays || []).find(d => String(d.id).toLowerCase() === String(id || '').toLowerCase());
      const scale = Number(screen.devicePixelRatio) || ratio || 1;
      if (!display || taken.has(String(display.id))) return;
      taken.add(String(display.id));
      targets.push({ display: String(display.id), width: Math.round(screen.width * scale), height: Math.round(screen.height * scale) });
    });
    return targets;
  }

  // barStart places a bar barWidth wide at the top centre of an area areaWidth
  // wide, top pixels from its top.
  function barStart(areaWidth, barWidth, top) {
    return { x: Math.max(0, Math.round((areaWidth - barWidth) / 2)), y: top };
  }

  // makeDraggable lets grip move box (position: fixed) around the window.
  function makeDraggable(box, grip, win) {
    let drag = null;
    grip.addEventListener('pointerdown', event => {
      event.preventDefault();
      const rect = box.getBoundingClientRect();
      drag = { id: event.pointerId, dx: event.clientX - rect.left, dy: event.clientY - rect.top };
      try { grip.setPointerCapture(event.pointerId); } catch (error) { /* gone */ }
    });
    grip.addEventListener('pointermove', event => {
      if (!drag || event.pointerId !== drag.id) return;
      const maxX = Math.max(0, win.innerWidth - box.offsetWidth), maxY = Math.max(0, win.innerHeight - box.offsetHeight);
      box.style.left = Math.max(0, Math.min(maxX, event.clientX - drag.dx)) + 'px';
      box.style.top = Math.max(0, Math.min(maxY, event.clientY - drag.dy)) + 'px';
    });
    // A smaller window must not leave the bar outside it.
    win.addEventListener('resize', () => {
      if (!box.style.left && !box.style.top) return;
      const rect = box.getBoundingClientRect();
      box.style.left = Math.max(0, Math.min(rect.left, win.innerWidth - box.offsetWidth)) + 'px';
      box.style.top = Math.max(0, Math.min(rect.top, win.innerHeight - box.offsetHeight)) + 'px';
    });
    const end = event => { if (drag && event.pointerId === drag.id) drag = null; };
    grip.addEventListener('pointerup', end);
    grip.addEventListener('pointercancel', end);
  }

  // --------------------------------------------------------- viewer page

  // createMonitorManager runs on the viewer page. api is the viewer's
  // window.DeskFerryViewer.
  function createMonitorManager(api, doc, win) {
    const $ = id => doc.getElementById(id);
    const views = new Map();   // display id -> window
    let split = false, mapped = false, restoreShare = null, plainFull = false;

    function displays() { return api.displays(); }
    function shareAll() {
      const shared = api.shared();
      if (shared && shared !== 'all') { if (restoreShare === null) restoreShare = shared; api.setDisplay('all'); }
    }
    function restore() {
      if (restoreShare !== null && !split && !mapped) { api.setDisplay(restoreShare); }
      restoreShare = null;
    }
    function setBodyMode() {
      doc.body.classList.toggle('elsewhere', split || mapped);
      const note = $('elsewhereNote');
      if (note) note.textContent = mapped ? 'The Work PC is shown full screen in ' + views.size + ' window' + (views.size === 1 ? '' : 's') + '.'
        : 'The Work PC\'s monitors are shown in ' + views.size + ' windows.';
      api.render();
    }

    function open(display, mode, features, withBar) {
      const id = String(display);
      const name = 'DeskFerryMonitor-' + id.replace(/[^A-Za-z0-9]/g, '');
      const child = win.open('monitor?id=' + encodeURIComponent(id) + '&mode=' + mode + (withBar ? '&bar=1' : ''), name, features);
      if (child) views.set(id, child);
      return child;
    }

    function closeViews() {
      const list = [...views.values()];
      views.clear();
      for (const child of list) { try { child.DeskFerryClosing = true; child.close(); } catch (error) { /* already closed */ } }
    }

    function toggleSplit() {
      if (mapped) return;
      if (split) { split = false; closeViews(); restore(); setBodyMode(); return; }
      const list = displays();
      if (list.length < 2) { api.notice('The Work PC has one monitor.', 'info'); return; }
      shareAll();
      split = true;
      const baseX = (win.screenX || 0) + 40, baseY = (win.screenY || 0) + 40;
      list.forEach((display, index) => {
        const box = fitRect(display.width, display.height, 900, 560);
        const features = 'popup,left=' + (baseX + 48 * index) + ',top=' + (baseY + 48 * index) + ',width=' + box.w + ',height=' + box.h;
        if (!open(display.id, 'split', features, false) && index === 0) api.notice('Allow pop-up windows for DeskFerry to show monitors in windows.', 'warning');
      });
      setBodyMode();
    }

    async function screenDetails() {
      if (typeof win.getScreenDetails !== 'function') return null;
      try { return await win.getScreenDetails(); } catch (error) { return null; }
    }

    function savedMap() {
      try { return JSON.parse(win.localStorage.getItem('deskferry.screen.monitorMap.' + api.destination()) || 'null'); } catch (error) { return null; }
    }

    function currentView() { return api.shared() || 'all'; }

    async function toggleFullscreen() {
      if (mapped) { exitMapped(); return; }
      if (plainFull || api.fullscreenElement()) { await api.exitFullscreen(); return; }
      // One Work PC monitor chosen in Display fills the screen this window is
      // on; the Monitors choices are for All monitors.
      const chosen = split ? (restoreShare || 'all') : currentView();
      if (split) toggleSplit();
      if (chosen !== 'all' && displays().length > 1) { await api.enterFullscreen(); return; }
      const details = await screenDetails();
      const screens = details ? orderedScreens(details.screens) : [];
      if (screens.length < 2) { await api.enterFullscreen(); return; }
      const map = resolveScreenMap(screens, displays(), currentView(), savedMap());
      if (!map.some(Boolean)) { api.notice('No screen is set to show the Work PC. Choose some in Monitors.', 'warning'); return; }
      if (map.some(id => id && id !== currentView())) shareAll();
      mapped = true;
      let first = true;
      screens.forEach((screen, index) => {
        if (!map[index]) return;
        const features = 'popup,left=' + screen.availLeft + ',top=' + screen.availTop + ',width=' + screen.availWidth + ',height=' + screen.availHeight;
        open(map[index], 'full', features, first);
        first = false;
      });
      if (views.size && api.matchResolution()) api.setMatch(matchTargets(screens, displays(), map, win.devicePixelRatio));
      if (!views.size) { mapped = false; api.notice('Allow pop-up windows for DeskFerry to show the Work PC full screen.', 'warning'); restore(); }
      setBodyMode();
    }

    function exitMapped() {
      if (!mapped) return;
      mapped = false;
      api.setMatch([]);
      closeViews();
      restore();
      setBodyMode();
      try { win.focus(); } catch (error) { /* not allowed */ }
    }

    // A monitor window closed by the user ends split windows or full screen.
    function viewClosed(id) {
      const child = views.get(String(id));
      if (!child || child.DeskFerryClosing) return;
      views.delete(String(id));
      if (mapped) exitMapped();
      else if (split) { split = false; closeViews(); restore(); setBodyMode(); }
    }

    // Monitors dialog: what each of this Mac's screens shows in full screen.
    async function showDialog() {
      const dialog = $('monitorDialog'), list = $('monitorRows'), note = $('monitorNote');
      const details = await screenDetails();
      const screens = details ? orderedScreens(details.screens) : [];
      list.replaceChildren();
      note.textContent = screens.length ? 'Choose what each of this Mac\'s screens shows in full screen.'
        : 'Showing the Work PC on several screens needs Chrome or Edge with permission to manage windows. In this browser, full screen fills the screen this window is on.';
      $('matchResolution').checked = api.matchResolution();
      const map = resolveScreenMap(screens, displays(), currentView(), savedMap());
      const choices = [['', 'Nothing'], ['all', 'All monitors']].concat(displays().map(d => [String(d.id), 'Work PC ' + d.label]));
      screens.forEach((screen, index) => {
        const row = doc.createElement('label');
        row.className = 'monitor-row';
        const name = doc.createElement('span');
        name.textContent = (screen.label || ('Screen ' + (index + 1))) + ' ' + screen.width + '×' + screen.height;
        const select = doc.createElement('select');
        select.dataset.key = screenKey(screen);
        for (const [value, label] of choices) {
          const option = doc.createElement('option');
          option.value = value; option.textContent = label;
          select.appendChild(option);
        }
        select.value = map[index];
        row.append(name, select);
        list.appendChild(row);
      });
      dialog.returnValue = '';
      dialog.showModal();
    }
    function saveDialog() {
      const saved = {};
      const selects = [...$('monitorRows').querySelectorAll('select')];
      for (const select of selects) saved[select.dataset.key] = select.value;
      api.setMatchResolution($('matchResolution').checked);
      if (plainFull) matchPlain();
      if (selects.length) try { win.localStorage.setItem('deskferry.screen.monitorMap.' + api.destination(), JSON.stringify(saved)); } catch (error) { /* storage unavailable */ }
      $('monitorDialog').close('save');
      if (mapped) { exitMapped(); toggleFullscreen(); }
    }
    if ($('monitorSave')) {
      $('monitorSave').addEventListener('click', event => { event.preventDefault(); saveDialog(); });
      $('monitorCancel').addEventListener('click', event => { event.preventDefault(); $('monitorDialog').close(); });
    }

    // matchPlain asks for the resolution of the one screen the viewer page
    // fills.
    function matchPlain() {
      api.setMatch(plainFull && api.matchResolution() ? matchTargets([win.screen], displays(), [currentView()], win.devicePixelRatio) : []);
    }

    // The viewer page's own floating bar in full screen.
    function setPlainFullscreen(on) {
      const changed = plainFull !== on;
      plainFull = on;
      if (changed) matchPlain();
      doc.body.classList.toggle('fs', on);
      const bar = doc.querySelector('.bar');
      if (on && bar) {
        bar.style.left = ''; bar.style.top = '';
        win.requestAnimationFrame(() => {
          const start = barStart(win.innerWidth, bar.offsetWidth, 12);
          bar.style.left = start.x + 'px'; bar.style.top = start.y + 'px';
        });
      } else if (bar) { bar.style.left = ''; bar.style.top = ''; }
    }
    if ($('barGrip')) makeDraggable(doc.querySelector('.bar'), $('barGrip'), win);

    function notify() {
      for (const child of views.values()) { try { if (child.DeskFerryMonitorDraw) child.DeskFerryMonitorDraw(); } catch (error) { /* closing */ } }
    }
    function stateChanged(look) {
      for (const child of views.values()) { try { if (child.DeskFerryMonitorState) child.DeskFerryMonitorState(look); } catch (error) { /* closing */ } }
      const splitBtn = $('splitBtn');
      if (splitBtn) {
        splitBtn.setAttribute('aria-pressed', split ? 'true' : 'false');
        splitBtn.disabled = displays().length < 2 || mapped;
      }
      $('fullBtn').setAttribute('aria-pressed', mapped || plainFull ? 'true' : 'false');
    }

    win.addEventListener('beforeunload', closeViews);
    return { toggleSplit, toggleFullscreen, exitMapped, viewClosed, showDialog, notify, stateChanged, setPlainFullscreen, isElsewhere: () => split || mapped, isMapped: () => mapped };
  }

  // ------------------------------------------------------ monitor windows

  function initMonitorView(doc, win) {
    const params = new URLSearchParams(win.location.search);
    const id = params.get('id') || 'all', mode = params.get('mode') || 'split', withBar = params.get('bar') === '1';
    const canvas = doc.getElementById('canvas'), ctx = canvas.getContext('2d', { alpha: false });
    const hint = doc.getElementById('fillHint');
    const viewer = () => { try { return win.opener && !win.opener.closed ? win.opener.DeskFerryViewer : null; } catch (error) { return null; } };
    if (!viewer()) { doc.body.textContent = 'Open this window from the DeskFerry Screen Viewer.'; return; }
    const label = viewer().displays().find(d => String(d.id) === id);
    doc.title = 'DeskFerry — ' + (label ? label.label : 'All monitors');

    let dst = { x: 0, y: 0, w: 0, h: 0 }, src = { x: 0, y: 0, w: 0, h: 0 };
    function draw() {
      const api = viewer();
      if (!api) return;
      const source = api.canvas();
      const ratio = win.devicePixelRatio || 1;
      const width = Math.round(win.innerWidth * ratio), height = Math.round(win.innerHeight * ratio);
      if (canvas.width !== width || canvas.height !== height) { canvas.width = width; canvas.height = height; }
      src = api.monitorRect(id);
      const box = fitRect(src.w, src.h, width, height);
      dst = { x: box.x / ratio, y: box.y / ratio, w: box.w / ratio, h: box.h / ratio };
      ctx.fillStyle = '#000';
      ctx.fillRect(0, 0, width, height);
      if (src.w > 0 && source.width > 0) {
        ctx.imageSmoothingEnabled = box.w < src.w;
        ctx.drawImage(source, src.x, src.y, src.w, src.h, box.x, box.y, box.w, box.h);
      }
    }
    win.DeskFerryMonitorDraw = draw;
    win.addEventListener('resize', draw);
    draw();

    // Input goes through the viewer while it is in control.
    const buttons = new Set();
    let move = null, moveQueued = false;
    const point = event => mapToMonitor(event.clientX, event.clientY, dst, src);
    function send(events) { const api = viewer(); if (api && api.isControlling()) api.sendInput(events); }
    canvas.addEventListener('pointerdown', event => {
      const api = viewer();
      if (!api || !api.isControlling()) return;
      event.preventDefault();
      const p = point(event), name = ['left', 'middle', 'right', 'x1', 'x2'][event.button];
      if (!p || !name) return;
      try { canvas.setPointerCapture(event.pointerId); } catch (error) { /* gone */ }
      buttons.add(name);
      send([{ t: 'button', b: name, down: true, x: p.x, y: p.y }]);
    });
    canvas.addEventListener('pointerup', event => {
      const p = point(event), name = ['left', 'middle', 'right', 'x1', 'x2'][event.button];
      if (!p || !name || !buttons.has(name)) return;
      buttons.delete(name);
      send([{ t: 'button', b: name, down: false, x: p.x, y: p.y }]);
    });
    canvas.addEventListener('pointermove', event => {
      const api = viewer();
      if (!api || !api.isControlling()) return;
      move = point(event);
      if (moveQueued) return;
      moveQueued = true;
      win.requestAnimationFrame(() => { moveQueued = false; if (move) send([{ t: 'move', x: move.x, y: move.y }]); move = null; });
    });
    canvas.addEventListener('wheel', event => {
      const api = viewer();
      if (!api || !api.isControlling()) return;
      event.preventDefault();
      const p = point(event);
      const dy = Math.round(-event.deltaY / (event.deltaMode === 1 ? 3 : 100) * 120), dx = Math.round(event.deltaX / (event.deltaMode === 1 ? 3 : 100) * 120);
      if (p && (dx || dy)) send([{ t: 'wheel', dx, dy, x: p.x, y: p.y }]);
    }, { passive: false });
    canvas.addEventListener('contextmenu', event => event.preventDefault());
    doc.addEventListener('keydown', event => {
      const api = viewer();
      if (!api) return;
      if (event.code === 'KeyC' && event.ctrlKey && event.altKey && event.shiftKey && !event.metaKey) { event.preventDefault(); if (!event.repeat) api.toggleControl(); return; }
      if (api.isControlling()) { event.preventDefault(); api.keyDown(event); return; }
      if (event.key === 'Escape' && mode === 'full') api.exitMonitors();
    }, true);
    doc.addEventListener('keyup', event => { const api = viewer(); if (api && api.isControlling()) { event.preventDefault(); api.keyUp(event); } }, true);
    win.addEventListener('blur', () => { const api = viewer(); if (api && api.isControlling()) api.releaseAll(); });

    // Full screen: a popup covers the screen's usable area; a click makes it
    // fill the screen.
    if (mode === 'full' && hint) {
      const update = () => { hint.hidden = !!doc.fullscreenElement; };
      hint.addEventListener('click', () => { doc.documentElement.requestFullscreen().catch(() => {}); });
      doc.addEventListener('fullscreenchange', () => { update(); draw(); });
      update();
    } else if (hint) {
      hint.hidden = true;
    }

    // The floating bar, in the first full-screen window.
    const bar = doc.getElementById('floatBar');
    if (withBar && bar) {
      bar.hidden = false;
      makeDraggable(bar, doc.getElementById('floatGrip'), win);
      const place = () => { const start = barStart(win.innerWidth, bar.offsetWidth, 12); bar.style.left = start.x + 'px'; bar.style.top = start.y + 'px'; };
      win.requestAnimationFrame(place);
      const gather = bar.querySelector('[data-act="gather"]');
      if (gather) gather.addEventListener('click', () => { const api = viewer(); if (api) api.gatherWindows(id); });
      const act = { control: 'toggleControl', sas: 'sendSAS', clip: 'toggleClipboardSync', sound: 'toggleSound', mic: 'toggleMic', privacy: 'togglePrivacy', monitors: 'showMonitors', exit: 'exitMonitors' };
      for (const [name, method] of Object.entries(act)) {
        const button = bar.querySelector('[data-act="' + name + '"]');
        if (button) button.addEventListener('click', () => { const api = viewer(); if (api) api[method](); });
      }
      win.DeskFerryMonitorState = look => {
        for (const [name, value] of Object.entries(look || {})) {
          const button = bar.querySelector('[data-act="' + name + '"]');
          if (!button) continue;
          button.setAttribute('aria-pressed', value.pressed ? 'true' : 'false');
          button.disabled = !value.enabled;
          if (value.title) button.title = value.title;
        }
      };
      const api = viewer();
      if (api) win.DeskFerryMonitorState(api.look());
    }
    win.addEventListener('beforeunload', () => { const api = viewer(); if (api && !win.DeskFerryClosing) api.viewClosed(id); });
  }

  const api = { monitorFrameRect, fitRect, mapToMonitor, screenKey, orderedScreens, defaultScreenMap, resolveScreenMap, matchTargets, barStart, createMonitorManager, initMonitorView };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.DeskFerryMonitors = api;
})(typeof window !== 'undefined' ? window : this);
