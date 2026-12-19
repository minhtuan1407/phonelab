'use strict';

const byId = id => document.getElementById(id);

function showText(element, value) {
  const text = cameraText(value);
  if (element.textContent !== text) element.textContent = text;
}

async function api(path, {body, signal, read = 'json', timeoutMs = 5500} = {}) {
  const controller = new AbortController();
  const cancel = () => controller.abort();
  if (signal?.aborted) cancel();
  signal?.addEventListener('abort', cancel, {once: true});
  const timeout = setTimeout(cancel, timeoutMs);
  try {
    const headers = {Accept: read === 'frame' ? 'image/jpeg' : read === 'video' ? 'application/octet-stream' : 'application/json'};
    const options = {headers, signal: controller.signal, cache: 'no-store', credentials: 'same-origin', redirect: 'error'};
    if (body !== undefined) {
      options.method = 'POST';
      headers['Content-Type'] = 'application/json';
      headers['X-Camera-Request'] = '1';
      options.body = JSON.stringify(body);
    }
    const response = await fetch(path, options);
    if (!response.ok) {
      const error = new Error('Camera request failed');
      error.status = response.status;
      if ((path === '/api/settings' || path === '/api/zoom') && response.status === 503 && body !== undefined) {
        error.settings = await response.json().catch(() => null);
      } else if (path === '/api/light' && [409, 503].includes(response.status)) {
        error.lightStatus = await response.json().catch(() => null);
      } else {
        await response.body?.cancel();
      }
      throw error;
    }
    if (response.status === 204 || read === 'none') {
      await response.body?.cancel();
      return null;
    }
    if (read === 'video') return await readCameraVideo(response);
    if (read === 'frame') {
      if (response.headers.get('Content-Type')?.split(';')[0].trim().toLowerCase() !== 'image/jpeg') {
        await response.body?.cancel();
        throw new Error('Expected a JPEG');
      }
      return await response.blob();
    }
    return await response.json();
  } finally {
    clearTimeout(timeout);
    signal?.removeEventListener('abort', cancel);
  }
}

function loginPage() {
  const playback = location.pathname === '/history-login';
  if (playback) {
    document.querySelector('.login-help').dataset.i18n = 'Sign in to watch recordings with sound.';
  }
  const form = byId('login-form');
  const username = byId('username');
  const password = byId('password');
  const submit = byId('sign-in');
  const reveal = byId('reveal');
  const error = byId('login-error');
  const language = byId('login-language');
  let errorMessage = '';
  function renderLogin() {
    if (playback) showText(document.querySelector('.login-help'), 'Sign in to watch recordings with sound.');
    const visible = password.type === 'text';
    showText(reveal, visible ? 'Hide' : 'Show');
    reveal.setAttribute('aria-label', cameraText(visible ? 'Hide password' : 'Show password'));
    showText(submit, submit.disabled ? 'Signing in…' : 'Sign in');
    showText(error, errorMessage);
    language.lang = document.documentElement.lang === 'vi' ? 'en' : 'vi';
    language.textContent = language.lang === 'en' ? 'English' : 'Tiếng Việt';
  }
  for (const input of [username, password]) {
    input.addEventListener('input', () => input.setCustomValidity(''));
    input.addEventListener('invalid', () => {
      if (input.validity.valueMissing) {
        input.setCustomValidity(cameraText(input === username ? 'Enter your username.' : 'Enter your password.'));
      }
    });
  }
  language.addEventListener('click', () => {
    document.documentElement.lang = language.lang;
    localizeCameraLabels();
    for (const input of [username, password]) input.setCustomValidity('');
    renderLogin();
  });
  reveal.addEventListener('click', () => {
    password.type = password.type === 'password' ? 'text' : 'password';
    renderLogin();
  });
  window.addEventListener('pagehide', () => { password.value = ''; password.type = 'password'; renderLogin(); });
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (submit.disabled) return;
    submit.disabled = true;
    errorMessage = '';
    renderLogin();
    try {
      // Password verification can use the server's full 16-second write window.
      await api('/api/login', {
        body: {username: username.value, password: password.value,
          ...(byId('remember').checked ? {remember: '1'} : {})},
        read: 'none', timeoutMs: 18000,
      });
      password.value = '';
      location.replace(playback ? '/playback' : '/');
    } catch (failure) {
      if (failure.status === 401) {
        errorMessage = 'Check your username and password, then try again.';
        password.value = '';
        password.type = 'password';
        password.focus();
      } else if (failure.status === 429) {
        errorMessage = 'Too many sign-in attempts. Wait a moment and try again.';
      } else {
        errorMessage = 'Could not sign in. Check your home network connection and try again.';
      }
      submit.disabled = false;
      renderLogin();
    }
  });
  renderLogin();
}

// Keep access to the call controls while the live picture fills the screen.
// On phones without element fullscreen, use the same layout inside the tab.
function cameraFullscreen() {
  const header = document.querySelector('.topbar');
  const tabs = document.querySelector('.view-switch');
  const controls = byId('controls');
  let target = null;
  function setExpanded(node) {
    const button = (node || target)?.querySelector('.expand');
    if (!button) return;
    const expanded = !!node;
    (node || target).classList.toggle('expanded', expanded);
    document.body.classList.toggle('cinema', expanded);
    button.setAttribute('aria-label', cameraText(expanded ? 'Exit full screen' : 'Full screen'));
    header.inert = tabs.inert = controls.inert = expanded;
    byId('playback-panel').classList.toggle('cinema-mode', node === byId('watch'));
    target = node;
    if (!expanded && button.id === 'expand-live' && !byId('placeholder').hidden) {
      button.hidden = true;
      byId('view-live').focus({preventScroll:true});
    } else button.focus({preventScroll:true});
  }
  function close() {
    if (!target) return;
    if (document.fullscreenElement === target) document.exitFullscreen().catch(() => {});
    setExpanded(null);
  }
  function bind(button, node) {
    button.addEventListener('click', () => {
      if (target) return close();
      setExpanded(node);
      if (document.fullscreenEnabled && node.requestFullscreen) {
        // The in-tab layout also covers a declined native fullscreen request.
        node.requestFullscreen().catch(() => {});
      }
    });
  }
  bind(byId('expand-live'), document.querySelector('.monitor'));
  bind(byId('expand-history'), byId('watch'));
  document.addEventListener('fullscreenchange', () => {
    if (target && !document.fullscreenElement) setExpanded(null);
  });
  document.addEventListener('keydown', event => {
    if (event.key === 'Escape' && target) {
      event.preventDefault();
      close();
    }
  });
  return close;
}

function viewerPage() {
  const surface = byId('surface');
  const lensGroup = byId('lenses');
  const zoomGroup = byId('zoom-options');
  const lightButton = byId('light-toggle');
  const modeForm = byId('mode-form');
  const resolutionChoice = byId('resolution-choice');
  const rateChoice = byId('frame-rate');
  const rotationChoice = byId('rotation-choice');
  const rotationDegrees = byId('rotation-degrees');
  const modeNames = {viewers: 'While viewing', always: 'Continuous detection'};
  const nightNames = {auto: 'Automatic lighting', day: 'Day mode', night: 'Night mode'};
  const resolutions = ['480', '720', '1080', '1440', '2160', 'max'];
  const zooms = ['1', '2', '3', '4'];
  const frameRates = ['1', '2', '3', '5', '15', '30', '60'];
  const defaults = {rotation: '0', resolution: '480', zoom: '1', maxFps: '1'};
  const detections = {pending: 'Checking for people…', clear: 'No person detected', person: 'Person detected',
    paused: 'Person detection is paused during fast video.', unavailable: 'Detection unavailable'};
  const heatLabels = {normal: 'Normal', warm: 'Warm', hot: 'Hot', unknown: 'Unknown'};
  const lightStates = {off: 'The light is off.', starting: 'Turning the light on…', on: 'The light is on.',
    stopping: 'Turning the light off…', unavailable: 'The light is unavailable.'};
  const lightReasons = {lens: 'Choose the main lens to use the light.', stream: 'The light is unavailable at this resolution.',
    viewer: 'Wait for the live picture to use the light.', camera: 'Wait for the live picture to use the light.'};
  const states = new Set(['idle', 'starting', 'live', 'cooling', 'unavailable']);
  let status = null;
  let lensList = [];
  let lensSignature = '';
  let expectedLens = null;
  let expectedUntil = 0;
  let savedSettings = null;
  let editable = false;
  let awaitingSettings = null;
  const pendingPicture = {};
  let settingsReadAt = 0;
  let pollController = null;
  let timer = 0;
  let freshnessTimer = 0;
  let visibleURL = null;
  let fast = null;
  let videoUnavailable = typeof cameraVideoSupported !== 'function' || !cameraVideoSupported();
  let refreshForVideo = false;
  let candidate = null;
  let dimensions = '';
  let action = '';
  let failedConnection = false;
  let lightNotice = '';
  let lightUnconfirmed = false;
  let lightDeadline = 0;
  let lightTimer = 0;
  const closeFullscreen = cameraFullscreen();
  const playback = createPlayback(closeFullscreen);
  let viewingHistory = location.pathname === '/playback';
  let pageActive = !viewingHistory;
  let leaving = false;
  let online = navigator.onLine;
  const audio = createCameraIntercom(signInAgain);
  const controlsToggle = byId('controls-toggle');
  const controls = byId('controls');
  function showControls(open) {
    if (open) closeFullscreen();
    controls.hidden = !open;
    showText(byId('controls-label'), open ? 'Hide controls' : 'Controls');
    controlsToggle.setAttribute('aria-expanded', String(open));
    document.body.classList.toggle('with-controls', open);
    audio.render();
  }
  controlsToggle.addEventListener('click', () => showControls(controls.hidden));
  document.addEventListener('keydown', event => {
    if (event.key === 'Escape' && !controls.hidden && !event.defaultPrevented) {
      showControls(false);
      controlsToggle.focus();
    }
  });
  const locale = document.documentElement.lang;
  const temperatureNumber = new Intl.NumberFormat(locale, {minimumFractionDigits: 1, maximumFractionDigits: 1});
  const viewNumber = new Intl.NumberFormat(locale, {maximumFractionDigits: 2, useGrouping: false});

  function resolutionName(value) {
    if (value === 'max') return 'Maximum detail';
    if (value === '2160') return '4K widescreen';
    return value + 'p';
  }

  function lensSize(lens, shape) {
    const width = lens?.[shape + 'Width'], height = lens?.[shape + 'Height'];
    return Number.isSafeInteger(width) && width > 0 && Number.isSafeInteger(height) && height > 0
      ? {width, height, shortEdge: Math.min(width, height)} : null;
  }

  function audioAvailability() {
    if (!pageActive || document.hidden || leaving || action === 'logout') return 'Sound is off.';
    if (!online || failedConnection) return 'Connection lost. Sound is off.';
    if (!status) return 'Waiting for the camera.';
    if (status.state === 'cooling' || status.thermal === 'hot') return 'Sound is off while the phone cools.';
    if (!['normal', 'warm'].includes(status.thermal)) return 'Waiting for the phone’s temperature.';
    return '';
  }

  function lightRestriction() {
    if (!online || failedConnection) return 'Cannot reach the camera';
    if (!status || !pageActive || document.hidden || leaving) return 'Waiting for camera';
    if (lightUnconfirmed) return 'The camera could not confirm the light state.';
    if (status.state === 'cooling' || status.thermal === 'hot') return 'Wait for the phone to cool before turning on the light.';
    if (!['normal', 'warm'].includes(status.thermal)) return 'Waiting for the phone’s temperature before turning on the light.';
    if (status.lightReason === 'thermal') return 'Wait for the phone to cool before turning on the light.';
    if (Object.prototype.hasOwnProperty.call(lightReasons, status.lightReason)) return lightReasons[status.lightReason];
    if (status.lightAvailable !== true || !Object.prototype.hasOwnProperty.call(lightStates, status.light)) return 'The light is unavailable.';
    if (status.state !== 'live') return 'Wait for the live picture to use the light.';
    return '';
  }

  function renderLight() {
    const fresh = status && online && !failedConnection && pageActive && !document.hidden && !leaving && !lightUnconfirmed;
    const state = fresh ? status.light : null;
    const turnOff = state === 'on' || state === 'starting';
    // Android ends an unconfirmed turn before it offers another manual attempt.
    const retry = state === 'unavailable' && status.lightReason === 'unconfirmed';
    const restriction = lightRestriction();
    const turnOn = (state === 'off' || retry) && !restriction;
    const disabled = String(!!action || !(turnOn || turnOff));
    if (lightButton.getAttribute('aria-disabled') !== disabled) lightButton.setAttribute('aria-disabled', disabled);
    showText(byId('light-label'), turnOff ? 'Turn light off' : 'Turn light on');
    const timeLeft = state === 'on' ? Math.max(0, lightDeadline - performance.now()) : 0;
    const seconds = Math.ceil(timeLeft / 1000);
    const active = String(seconds > 0);
    if (lightButton.dataset.active !== active) lightButton.dataset.active = active;
    let message = restriction || (retry ? 'The camera could not confirm the light. You can try turning it on again.' : lightStates[state]);
    if (turnOff || state === 'stopping') message = lightStates[state];
    if (state === 'on' && !seconds) message = 'Waiting for the camera to confirm the light state.';
    if (action === 'light') message = 'Sending your request…';
    const feedback = [lightNotice, lightUnconfirmed && lightNotice ? '' : message].filter(Boolean);
    lightButton.closest('figcaption').dataset.lightIdle = String(turnOn && !retry && !lightNotice && !action);
    showText(byId('light-feedback'), feedback.map(value => cameraText(value)).join(' '));
    const remaining = seconds ? cameraText(seconds === 1 ? '1 second left.' : '{seconds} seconds left.', {seconds}) : '';
    showText(byId('light-time'), remaining);
    if (seconds && !lightTimer) {
      const nextSecond = Math.ceil(timeLeft - (seconds - 1) * 1000);
      lightTimer = setTimeout(() => { lightTimer = 0; renderLight(); }, nextSecond);
    } else if (!seconds && lightTimer) {
      clearTimeout(lightTimer);
      lightTimer = 0;
    }
  }

  function discardCandidate() {
    if (!candidate) return;
    candidate.image.removeAttribute('src');
    URL.revokeObjectURL(candidate.url);
    candidate = null;
  }

  function stopVideo() {
    if (!fast) return;
    const previous = fast;
    fast = null;
    previous.controller.abort();
    clearTimeout(previous.timer);
    previous.player.close();
    clearTimeout(freshnessTimer);
    dimensions = '';
  }

  function clearFrame() {
    stopVideo();
    clearTimeout(freshnessTimer);
    discardCandidate();
    if (visibleURL) {
      surface.replaceChildren();
      URL.revokeObjectURL(visibleURL);
      visibleURL = null;
    }
    dimensions = '';
  }

  function selectedLens() {
    return lensList.find(lens => lens.id === status?.selected);
  }

  function appliedZoom(data) {
    if (Number.isFinite(data?.appliedZoom) && data.appliedZoom >= 1) return data.appliedZoom;
    // Earlier helpers always deliver the full sensor view and omit the zoom fields.
    return data && data.appliedZoom === undefined && data.effectiveZoom === undefined && data.zoom === undefined ? 1 : null;
  }

  function hasGeneration(data) {
    return Number.isSafeInteger(data?.generation) && data.generation >= 0;
  }

  function wantsFast(data) {
    return ['15', '30', '60'].includes(data?.maxFps);
  }

  function eligibleVideo(data) {
    // Android knows whether the current light and automatic night-mode sample permit this encoder.
    return wantsFast(data) && data.videoEligible === true && data.selected === '0' && data.thermal === 'normal' &&
      data.state !== 'cooling' &&
      Number.isInteger(data.videoRotation) && data.videoRotation >= 0 && data.videoRotation < 360;
  }

  function videoNotice(data) {
    if (!wantsFast(data)) return '';
    if (data.state === 'cooling' || data.thermal === 'hot') return 'Fast video pauses while the phone cools.';
    if (data.thermal === 'warm') return 'The standard view is in use while the phone is warm.';
    if (eligibleVideo(data)) return videoUnavailable && !data.videoActive ? 'This browser uses the standard view.' : '';
    if (data.selected !== '0') return 'Fast video uses the main lens.';
    if (data.night === 'night' || data.nightActive) return 'The standard view is in use in night mode.';
    if (['on', 'starting', 'stopping'].includes(data.light)) return 'The standard view is in use while the camera light is on.';
    if (videoUnavailable) return data.videoActive ? '' : 'This browser uses the standard view.';
    return 'The camera is using the standard view.';
  }

  function displayRate(stream) {
    const now = performance.now(), times = stream.drawTimes;
    while (times.length && times[0] <= now - 2000) times.shift();
    const elapsed = now - stream.firstPaintAt;
    if (elapsed < 400) return null;
    const count = Math.max(0, times.length - (elapsed < 2000 ? 1 : 0));
    return 1000 * count / Math.min(2000, elapsed);
  }

  function feedMessage() {
    if (!pageActive || document.hidden) return ['Paused', 'Live view is paused', ''];
    if (action === 'logout') return ['Signing out', 'Signing out…', ''];
    if (action === 'lens' || expectedLens) return ['Switching', 'Switching lenses…', ''];
    if (action === 'zoom') return ['Adjusting', 'Changing camera zoom…', ''];
    if (failedConnection) return ['Connecting', 'Cannot reach the camera', 'Check your home network. Live view will try again automatically.'];
    if (status?.thermal === 'hot') return ['Cooling', 'The phone is cooling down', 'Live view will return automatically when the phone cools.'];
    if (status && !hasGeneration(status)) return ['Waiting', 'Waiting for camera details', 'Live view will try again automatically.'];
    if (videoUnavailable && wantsFast(status) && status.videoActive && status.state === 'live') {
      return ['Waiting', 'Fast video is in use.', locale === 'vi'
        ? 'Ask the administrator to choose 5 fps or lower for this browser.' : 'Choose 5 fps or lower for this browser.'];
    }
    switch (status?.state) {
      case 'idle': return ['Idle', 'Waiting for the camera to start', ''];
      case 'starting': return ['Starting', 'The camera is starting', ''];
      case 'cooling': return ['Cooling', 'The phone is cooling down', 'Live view will return automatically when the phone cools.'];
      case 'unavailable': {
        const reason = typeof status.message === 'string' ? status.message.trim().slice(0, 160) : '';
        const code = /^Android camera error (\d{1,2})$/.exec(reason);
        const detail = code ? cameraText('Android camera error {code}', {code: code[1]})
          : locale === 'en' || Object.prototype.hasOwnProperty.call(cameraVietnamese, reason) ? cameraText(reason) : '';
        return ['Unavailable', 'The camera is unavailable', [detail, cameraText('Trying again automatically.')].filter(Boolean).join(' ')];
      }
      case 'live':
        if (Object.keys(pendingPicture).length) return ['Waiting', 'Waiting for the new camera view', ''];
        return visibleURL || fast?.visible ? ['Live', '', ''] : ['Waiting', 'Waiting for a picture', 'Live view will try again automatically.'];
      default: return ['Connecting', 'Connecting to camera…', ''];
    }
  }

  function render() {
    audio.setAvailability(audioAvailability());
    const [label, title, detail] = feedMessage();
    const live = label === 'Live';
    const cooling = label === 'Cooling';
    const stage = surface.parentElement;
    stage.dataset.state = live ? 'live' : cooling ? 'cooling' : 'waiting';
    stage.querySelector('.source').hidden = !live && label !== 'Starting';
    byId('current-lens').hidden = !live;
    byId('expand-live').hidden = !live && !stage.closest('.expanded');
    byId('see-recordings').hidden = !cooling && label !== 'Unavailable' && !failedConnection;
    showText(byId('feed-state'), label);
    byId('feed-state').dataset.tone = live ? 'live' : status?.state === 'cooling' ? 'warm' : '';
    showText(byId('frame-message'), title);
    showText(byId('frame-detail'), detail);
    showText(byId('video-feedback'), videoNotice(status));
    byId('placeholder').hidden = live;
    const lens = selectedLens();
    const lensName = cameraText(lens?.name || 'Camera');
    showText(byId('current-lens'), lens && !/lens$/i.test(lens.name) ? cameraText('{lens} lens', {lens: lensName}) : lensName);
    const rate = status?.fps;
    const fps = Number.isFinite(rate) && rate > 0 ? cameraText(fast?.visible ? '{rate} fps captured' : '{rate} fps',
      {rate: viewNumber.format(Number(rate.toFixed(1)))}) : '';
    const display = fast?.visible ? displayRate(fast) : null;
    const shown = fast?.visible ? (display === null ? cameraText('Measuring display rate…')
      : cameraText('{rate} fps shown', {rate: viewNumber.format(Number(display.toFixed(1)))})) : '';
    const zoom = live ? appliedZoom(status) : null;
    const tier = fast?.visible ? '720' : status?.effectiveResolution ?? '480';
    const native = lensSize(lens, 'native'), wide = lensSize(lens, 'wide');
    const lensTiers = Array.isArray(lens?.resolutions) ? resolutions.filter(value => value !== 'max' && lens.resolutions.includes(value)) : [];
    const wideLimit = wide?.shortEdge ?? Number(lensTiers[lensTiers.length - 1]);
    const limited = !fast?.visible && Number(tier) === wideLimit && wideLimit < Number(status?.resolution);
    const atNative = !fast?.visible && status?.resolution === 'max' && Number(tier) === native?.shortEdge;
    const tierLabel = atNative ? cameraText('Maximum detail') : /^[1-9]\d{1,4}$/.test(tier)
      ? limited ? cameraText('{resolution}p (lens limit)', {resolution: tier}) : tier + 'p' : '';
    const zoomLabel = zoom === null ? cameraText('Zoom unconfirmed') : cameraText('{zoom}× zoom', {zoom: viewNumber.format(zoom)});
    showText(byId('frame-info'), live ? [dimensions, tierLabel, zoomLabel, fps, shown].filter(Boolean).join(' · ') : '');
    const detection = status?.videoActive && status.detection === 'paused' ? detections.paused
      : live ? (detections[status.detection] || 'Detection unavailable') : 'Waiting for camera';
    showText(byId('detection'), detection);
    byId('detection').dataset.tone = live && status.detection === 'person' ? 'person' : '';
    const light = live && typeof status.nightActive === 'boolean'
      ? (status.nightActive ? 'Low-light view' : 'Day view') : 'Waiting for camera';
    showText(byId('light-state'), light);
    const temp = status?.tempC;
    showText(byId('temperature'), Number.isFinite(temp) ? temperatureNumber.format(temp) + ' °C' : 'Unavailable');
    const heat = status?.thermal || 'unknown';
    showText(byId('thermal'), heatLabels[heat] || 'Unknown');
    byId('thermal').dataset.tone = heat;
    renderLight();
    for (const button of lensGroup.children) {
      button.disabled = !status || !!action || button.dataset.available !== 'true';
      button.setAttribute('aria-pressed', String(status?.selected === button.value));
    }
    const maxZoom = lens?.maxZoom;
    showText(byId('zoom-description'), status?.videoActive ? 'Everyone sees the same zoom.'
      : 'Everyone sees the same zoom. The camera looks for people in that view.');
    byId('camera-zoom').hidden = lens ? !Number.isInteger(maxZoom) : !lensList.some(item => Number.isInteger(item.maxZoom));
    for (const button of zoomGroup.children) {
      button.disabled = !status || !!action || !Number.isInteger(maxZoom) || Number(button.value) > maxZoom;
      button.setAttribute('aria-pressed', String(zoom !== null && (status.effectiveZoom ?? '1') === button.value &&
        Math.abs(zoom - Number(button.value)) < 0.05));
    }
    const zoomLimit = Number.isInteger(maxZoom) && maxZoom < 4 ? ' ' + cameraText('This lens supports up to {zoom}×.', {zoom: maxZoom}) : '';
    showText(byId('zoom-limit'), zoomLimit);
    byId('sign-out').disabled = !!action;
    byId('view-live').disabled = byId('view-playback').disabled = action === 'logout';
    byId('camera-settings').hidden = !editable;
    byId('mode-options').disabled = !editable || !!action;
    byId('night-choice').disabled = !editable || !!action;
    for (const option of resolutionChoice.options) {
      const available = option.value === '480' ||
        lensList.some(item => item.available && Array.isArray(item.resolutions) && item.resolutions.includes(option.value));
      option.disabled = !available;
      option.hidden = !available && option.value !== savedSettings?.resolution;
    }
    resolutionChoice.disabled = !editable || !!action || !Array.from(resolutionChoice.options).some(o => o.value !== '480' && !o.disabled);
    const requested = resolutionChoice.value;
    const size = requested === 'max' ? native : requested === '2160' ? wide : null;
    const resolutionLimit = size ? ' ' + cameraText('This lens uses {width} × {height} at this setting.', size)
      : wideLimit < Number(requested) ? ' ' + cameraText('This lens uses up to {height}p.', {height: wideLimit}) : '';
    showText(byId('resolution-limit'), resolutionLimit);
    rateChoice.disabled = !editable || !!action;
    rotationChoice.disabled = !editable || !!action;
    const custom = rotationChoice.value === 'custom';
    byId('custom-rotation').hidden = !custom;
    rotationDegrees.disabled = !editable || !!action || !custom;
    const rotation = draftRotation();
    byId('save-mode').disabled = !editable || !!action || !savedSettings || rotation === null ||
      (modeForm.elements.mode.value === savedSettings.mode && modeForm.elements.night.value === savedSettings.night &&
       rotation === savedSettings.rotation && resolutionChoice.value === savedSettings.resolution && rateChoice.value === savedSettings.maxFps);
  }

  function validCameraStatus(data) {
    return states.has(data?.state) && typeof data.selected === 'string' && Array.isArray(data.lenses);
  }

  function acceptStatus(data, requestedAt) {
    if (!validCameraStatus(data)) throw new Error('Invalid camera status');
    const changed = key => status && status[key] !== data[key];
    if (!hasGeneration(data) || status?.selected !== data.selected || status?.generation !== data.generation ||
        ['rotation', 'resolution', 'effectiveResolution', 'zoom', 'effectiveZoom', 'appliedZoom', 'width', 'height'].some(changed) ||
        (data.state !== 'live' && (visibleURL || fast?.visible)) ||
        (visibleURL && (data.videoActive || (!videoUnavailable && eligibleVideo(data)))) ||
        (fast && (!eligibleVideo(data) || (status?.videoActive && !data.videoActive) ||
          ['mode', 'night', 'maxFps', 'videoRotation'].some(changed)))) clearFrame();
    if (['mode', 'night', 'rotation', 'resolution', 'zoom', 'maxFps'].some(changed)) settingsReadAt = 0;
    if (changed('selected') || changed('light') || changed('lightReason')) lightNotice = '';
    status = data;
    lightUnconfirmed = false;
    clearTimeout(lightTimer);
    lightTimer = 0;
    // A slow reply must not add network transit time to the handset's remaining turn.
    const seconds = data.lightSeconds;
    lightDeadline = data.light === 'on' && Number.isInteger(seconds) && seconds > 0 && seconds <= 60
      ? requestedAt + seconds * 1000 : 0;
    failedConnection = false;
    for (const [key, change] of Object.entries(pendingPicture)) {
      if (!hasGeneration(data) || data.state !== 'live' || data.generation === change.previousGeneration ||
          (data[key] ?? defaults[key]) !== change.value) continue;
      if (key === 'zoom') showText(byId('zoom-feedback'), '');
      delete pendingPicture[key];
    }
    if (awaitingSettings && Object.entries(awaitingSettings).every(([key, value]) =>
        (key === 'maxFps' ? data.maxFps : data[key] ?? defaults[key]) === value && !(key in pendingPicture))) {
      awaitingSettings = null;
      showText(byId('mode-feedback'), 'The camera confirmed your saved settings.');
    }
    if (expectedLens === data.selected) expectedLens = null;
    if (expectedLens && performance.now() >= expectedUntil) {
      expectedLens = null;
      showText(byId('lens-feedback'), 'The camera kept a different lens. You can choose again.');
    }
    const signature = JSON.stringify(data.lenses);
    if (signature !== lensSignature) {
      lensList = data.lenses.filter(lens => typeof lens?.id === 'string' && typeof lens.name === 'string');
      const focused = lensGroup.contains(document.activeElement) ? document.activeElement.value : null;
      const buttons = lensList.map(lens => {
        const button = document.createElement('button');
        button.type = 'button';
        button.className = 'lens-button';
        button.value = lens.id;
        button.dataset.available = String(lens.available === true);
        const name = cameraText(lens.name);
        button.textContent = lens.available ? name : cameraText('{lens} (unavailable)', {lens: name});
        return button;
      });
      lensGroup.replaceChildren(...buttons);
      lensSignature = signature;
      if (focused) buttons.find(button => button.value === focused)?.focus();
    }
    render();
  }

  async function presentFrame(blob, signal, observed) {
    const image = new Image();
    const name = cameraText(selectedLens()?.name || 'selected');
    image.alt = cameraText('Live view from the {lens} camera', {lens: locale === 'vi' ? name.toLocaleLowerCase('vi') : name});
    const url = URL.createObjectURL(blob);
    candidate = {image, url};
    try {
      image.src = url;
      await image.decode();
      if (signal.aborted || status !== observed || candidate?.url !== url) return;
      const oldURL = visibleURL;
      surface.replaceChildren(image);
      visibleURL = url;
      candidate = null;
      if (oldURL) URL.revokeObjectURL(oldURL);
      byId('surface').parentElement.classList.toggle('portrait-feed', image.naturalHeight > image.naturalWidth);
      dimensions = image.naturalWidth + ' × ' + image.naturalHeight;
      clearTimeout(freshnessTimer);
      freshnessTimer = setTimeout(() => { clearFrame(); render(); }, highDetail(observed) ? 7000 : 4000);
      render();
    } finally {
      if (candidate?.url === url) discardCandidate();
    }
  }

  function stopStatusRequests() {
    clearTimeout(timer);
    pollController?.abort();
    pollController = null;
    discardCandidate();
  }

  function stopPolling(clear = true) {
    stopStatusRequests();
    if (clear) clearFrame();
    else stopVideo();
  }

  function signInAgain() {
    if (leaving) return;
    leaving = true;
    stopPolling();
    status = null;
    editable = false;
    render();
    location.replace('/login');
  }

  function validSettings(settings) {
    const rotation = settings?.rotation ?? defaults.rotation;
    return Object.prototype.hasOwnProperty.call(modeNames, settings?.mode) && Object.prototype.hasOwnProperty.call(nightNames, settings.night) &&
      typeof rotation === 'string' && /^(0|[1-9]\d{0,2})$/.test(rotation) && Number(rotation) < 360 &&
      resolutions.includes(settings.resolution ?? defaults.resolution) && zooms.includes(settings.zoom ?? defaults.zoom) &&
      frameRates.includes(settings.maxFps ?? defaults.maxFps);
  }

  function draftRotation() {
    if (rotationChoice.value !== 'custom') return rotationChoice.value;
    const angle = rotationDegrees.valueAsNumber;
    return Number.isInteger(angle) && angle >= 0 && angle < 360 ? String(angle) : null;
  }

  function applySettings(settings, preserveDraft) {
    if (!validSettings(settings)) throw new Error('Invalid camera settings');
    const next = {mode: settings.mode, night: settings.night, rotation: settings.rotation ?? defaults.rotation,
      resolution: settings.resolution ?? defaults.resolution, zoom: settings.zoom ?? defaults.zoom,
      maxFps: settings.maxFps ?? defaults.maxFps};
    for (const key of ['mode', 'night', 'resolution', 'maxFps']) {
      const control = modeForm.elements[key];
      if (!preserveDraft || !savedSettings || control.value === savedSettings[key]) control.value = next[key];
    }
    const rotation = next.rotation;
    if (!preserveDraft || !savedSettings ||
        (rotation !== savedSettings.rotation && draftRotation() === savedSettings.rotation)) {
      rotationDegrees.value = rotation;
      rotationChoice.value = Number(rotation) % 90 === 0 ? rotation : 'custom';
    }
    savedSettings = next;
    showText(byId('saved-mode'), [modeNames[next.mode], nightNames[next.night], resolutionName(next.resolution), rotation + '°',
      cameraText('{rate} fps', {rate: next.maxFps})].map(value => cameraText(value)).join(' · '));
    // Another viewer can supersede a saved change while this camera is restarting.
    for (const [key, change] of Object.entries(pendingPicture)) {
      if (next[key] !== change.value) {
        delete pendingPicture[key];
        if (key === 'zoom') showText(byId('zoom-feedback'), '');
      }
    }
    if (awaitingSettings && Object.entries(awaitingSettings).some(([key, value]) => next[key] !== value)) {
      awaitingSettings = null;
      showText(byId('mode-feedback'), 'Another change replaced the saved settings.');
    }
  }

  async function readSettings(signal) {
    try {
      const settings = await api('/api/settings', {signal});
      if (signal.aborted) return;
      applySettings(settings, true);
      editable = settings.editable === true;
      if (byId('mode-feedback').dataset.readError) {
        showText(byId('mode-feedback'), '');
        delete byId('mode-feedback').dataset.readError;
      }
      settingsReadAt = performance.now() + (Object.keys(pendingPicture).length ? 1800 : 30000);
    } catch (error) {
      if (signal.aborted) return;
      if (error.status === 401) { signInAgain(); return; }
      if (error.status === 403) editable = false;
      settingsReadAt = performance.now() + 5000;
      byId('mode-feedback').dataset.readError = 'true';
      showText(byId('mode-feedback'), 'Could not read the camera settings. Trying again automatically.');
    }
    render();
  }

  function highDetail(data) {
    return data.resolution === 'max' || Number(data.effectiveResolution) >= 1440;
  }

  function startVideo(observed) {
    if (fast) return;
    clearFrame();
    const stream = {controller: new AbortController(), after: 0, timer: 0, visible: false, paintedAt: 0,
      firstPaintAt: 0, nextRateAt: 0, drawTimes: []};
    const {signal} = stream.controller;
    function expirePicture() {
      if (fast !== stream) return;
      const remaining = stream.paintedAt + 3000 - performance.now();
      if (remaining > 0) {
        freshnessTimer = setTimeout(expirePicture, remaining);
      } else {
        surface.replaceChildren();
        stream.visible = false;
        stream.drawTimes.length = 0;
        dimensions = '';
        render();
      }
    }
    function showCanvas(canvas) {
      if (fast !== stream || document.hidden || !pageActive || !status?.videoActive || status.state !== 'live') return;
      stream.paintedAt = performance.now();
      stream.drawTimes.push(stream.paintedAt);
      if (stream.drawTimes.length > 240) stream.drawTimes.shift();
      const size = canvas.width + ' × ' + canvas.height;
      if (stream.visible && dimensions === size && stream.paintedAt < stream.nextRateAt) return;
      if (!stream.visible) {
        const lens = cameraText(selectedLens()?.name || 'selected');
        canvas.setAttribute('role', 'img');
        canvas.setAttribute('aria-label', cameraText('Live view from the {lens} camera',
          {lens: locale === 'vi' ? lens.toLocaleLowerCase('vi') : lens}));
        surface.replaceChildren(canvas);
        stream.visible = true;
        stream.firstPaintAt = stream.paintedAt;
        clearTimeout(freshnessTimer);
        freshnessTimer = setTimeout(expirePicture, 3000);
      }
      byId('surface').parentElement.classList.toggle('portrait-feed', canvas.height > canvas.width);
      dimensions = size;
      stream.nextRateAt = stream.paintedAt + 500;
      render();
    }
    function unsupported() {
      if (fast !== stream) return;
      videoUnavailable = true;
      clearFrame();
      refreshForVideo = true;
      render();
    }
    stream.player = createCameraVideoPlayer(observed.videoRotation, Number(observed.maxFps), showCanvas, unsupported);
    fast = stream;
    function schedule(delay) {
      if (fast === stream) stream.timer = setTimeout(pull, delay);
    }
    async function pull() {
      if (fast !== stream) return;
      const wait = stream.player.pullDelay();
      if (wait > 0) { schedule(wait); return; }
      let group;
      try {
        const query = new URLSearchParams({generation: String(observed.generation), after: String(stream.after)});
        group = await api('/api/video?' + query, {signal, read: 'video', timeoutMs: 4000});
      } catch (error) {
        if (signal.aborted) return;
        if (error.status === 401) { signInAgain(); return; }
        if (error instanceof CameraVideoFormatError || [400, 404, 415].includes(error.status)) { unsupported(); return; }
        if (error.status === 409) {
          refreshForVideo = true;
          clearFrame();
          render();
        } else {
          // A new encoder or an unchanged sequence has no complete group yet.
          if (!stream.after || error.status !== 503) refreshForVideo = true;
          schedule(stream.after ? 100 : 200);
        }
        return;
      }
      if (signal.aborted) return;
      if (!group || !status?.videoActive || status.state !== 'live' || expectedLens || Object.keys(pendingPicture).length) {
        refreshForVideo = true;
        schedule(200);
        return;
      }
      const advance = (group.sequence - stream.after) >>> 0;
      if (stream.after && (advance === 0 || advance >= 0x80000000)) { schedule(250); return; }
      try {
        await stream.player.enqueue(group);
        stream.after = group.sequence;
        schedule(stream.player.pullDelay());
      } catch { unsupported(); }
    }
    pull();
  }

  function startPolling() {
    if (pollController || !pageActive || document.hidden || leaving || action) return;
    const controller = new AbortController();
    const {signal} = controller;
    pollController = controller;
    let statusReadAt = 0;
    async function refreshStatus() {
      const requestedAt = performance.now();
      const data = await api('/api/status', {signal});
      if (signal.aborted) return;
      acceptStatus(data, requestedAt);
      statusReadAt = performance.now() + 1000;
    }
    async function tick() {
      let delay = 1000;
      try {
        if (!status || expectedLens || refreshForVideo || performance.now() >= statusReadAt) {
          refreshForVideo = false;
          await refreshStatus();
          if (signal.aborted) return;
        }
        const observed = status;
        if (!hasGeneration(observed)) {
          statusReadAt = 0;
          return;
        }
        const resting = observed.state === 'cooling' || observed.state === 'unavailable';
        delay = resting ? 2400 : 650;
        if (!videoUnavailable && eligibleVideo(observed)) {
          // The status loop stays responsive to thermal/lens changes while a video request is pending.
          if (!expectedLens) startVideo(observed);
          delay = 200;
          return;
        }
        if (observed.videoActive === true) {
          // A JPEG-only viewer cannot displace another viewer's active video lease.
          delay = 400;
          return;
        }
        try {
          // A checked frame wakes an idle camera and only serves this exact capture session.
          const query = new URLSearchParams({lens: observed.selected, generation: String(observed.generation)});
          const blob = await api('/api/frame?' + query, {signal, read: 'frame', timeoutMs: highDetail(observed) ? 8000 : 5500});
          if (signal.aborted || status !== observed) return;
          if (observed.state === 'live' && !expectedLens && !Object.keys(pendingPicture).length) {
            await presentFrame(blob, signal, observed);
            const rate = Number.isFinite(observed.fps) && observed.fps > 0 ? observed.fps : 4;
            delay = Math.max(125, Math.min(2000, 1000 / rate));
          } else {
            statusReadAt = 0;
          }
        } catch (error) {
          if (signal.aborted) return;
          if (error.status === 401) { signInAgain(); return; }
          clearFrame();
          statusReadAt = 0;
          if (error.status === 409) {
            // A different video generation invalidates the picture. Audio still uses the last thermal reading.
            settingsReadAt = 0;
            render();
            await refreshStatus();
            delay = 125;
          } else {
            render();
          }
        }
      } catch (error) {
        if (signal.aborted) return;
        if (error.status === 401) { signInAgain(); return; }
        clearFrame();
        status = null;
        failedConnection = true;
        render();
      } finally {
        // Administrators can save a setting even while the camera service is offline.
        if (!signal.aborted && performance.now() >= settingsReadAt) await readSettings(signal);
        if (!signal.aborted) timer = setTimeout(tick, delay);
      }
    }
    tick();
  }

  function beginAction(name, clear = true) {
    action = name;
    if (name !== 'light' || !fast) stopPolling(clear);
    render();
  }
  function endAction() {
    action = '';
    render();
    startPolling();
  }

  async function writeSettings(path, changes) {
    let result, pending = false;
    try {
      result = await api(path, {body: changes});
    } catch (error) {
      if (error.settings?.saved !== true || !validSettings(error.settings)) throw error;
      result = error.settings;
      pending = true;
    }
    applySettings(path === '/api/settings' && !result ? {...savedSettings, ...changes} : result, path === '/api/zoom');
    for (const key of Object.keys(changes)) {
      if (!['zoom', 'rotation', 'resolution'].includes(key)) continue;
      const value = savedSettings[key];
      // A geometry change invalidates the previous capture even when the lens is the same.
      const previousGeneration = (status?.[key] ?? defaults[key]) === value ? null : status?.generation;
      pendingPicture[key] = {value, previousGeneration};
    }
    if (Object.keys(pendingPicture).length) settingsReadAt = 0;
    return pending;
  }

  function returnFocus(button, wasFocused) {
    if (wasFocused && !leaving && !document.hidden && document.activeElement === document.body) {
      button.focus({preventScroll: true});
    }
  }

  lightButton.addEventListener('click', async () => {
    if (lightButton.getAttribute('aria-disabled') === 'true' || action || !status) return;
    const state = status.light === 'on' || status.light === 'starting' ? 'off' : 'on';
    const requestedAt = performance.now();
    const videoAtRequest = fast;
    function acceptLightStatus(data) {
      // A newer capture or a thermal fallback can replace this stream before the light reply arrives.
      if (pageActive && !document.hidden && (!videoAtRequest || fast === videoAtRequest)) acceptStatus(data, requestedAt);
    }
    lightNotice = '';
    beginAction('light', false);
    try {
      const result = await api('/api/light', {body: {state}});
      if (!Object.prototype.hasOwnProperty.call(lightStates, result?.light) || typeof result.lightAvailable !== 'boolean') {
        throw new Error('Invalid light status');
      }
      acceptLightStatus(result);
    } catch (error) {
      if (error.status === 401) { signInAgain(); return; }
      if (validCameraStatus(error.lightStatus) && pageActive && !document.hidden) {
        acceptLightStatus(error.lightStatus);
        lightNotice = 'The light change was refused.';
      } else {
        lightNotice = 'The light request was not confirmed.';
        lightUnconfirmed = true;
      }
    } finally {
      // Start the next status read after the light reply, keeping the healthy media request and decoder.
      if (videoAtRequest) stopStatusRequests();
      endAction();
    }
  });

  lensGroup.addEventListener('click', async event => {
    const button = event.target.closest('button');
    if (!button || button.disabled || action || button.value === status?.selected) return;
    const wasFocused = document.activeElement === button;
    beginAction('lens');
    showText(byId('lens-feedback'), '');
    try {
      await api('/api/lens', {body: {id: button.value}, read: 'none'});
      expectedLens = button.value;
      expectedUntil = performance.now() + 3000;
    } catch (error) {
      if (error.status === 401) { signInAgain(); return; }
      showText(byId('lens-feedback'), 'Could not switch lenses. The current lens will reopen.');
    } finally {
      endAction();
      returnFocus(button, wasFocused);
    }
  });

  zoomGroup.addEventListener('click', async event => {
    const button = event.target.closest('button');
    if (!button || button.disabled || action || button.value === (pendingPicture.zoom?.value ?? status?.zoom)) return;
    const wasFocused = document.activeElement === button;
    beginAction('zoom');
    showText(byId('zoom-feedback'), 'Changing zoom…');
    try {
      await writeSettings('/api/zoom', {zoom: button.value});
      showText(byId('zoom-feedback'), 'Zoom saved. Waiting for the camera.');
    } catch (error) {
      if (error.status === 401) { signInAgain(); return; }
      showText(byId('zoom-feedback'), 'Could not change the zoom. Try again.');
    } finally {
      endAction();
      returnFocus(button, wasFocused);
    }
  });

  modeForm.addEventListener('input', event => {
    if (event.target === rotationChoice && rotationChoice.value !== 'custom') rotationDegrees.value = rotationChoice.value;
    showText(byId('mode-feedback'), '');
    render();
  });
  modeForm.addEventListener('submit', async event => {
    event.preventDefault();
    if (byId('save-mode').disabled) return;
    const changes = {};
    for (const key of ['mode', 'night', 'resolution', 'maxFps']) {
      if (modeForm.elements[key].value !== savedSettings[key]) changes[key] = modeForm.elements[key].value;
    }
    const rotation = draftRotation();
    if (rotation !== savedSettings.rotation) changes.rotation = rotation;
    beginAction('settings', 'rotation' in changes || 'resolution' in changes ||
      ('maxFps' in changes && (wantsFast(changes) || wantsFast(savedSettings))));
    awaitingSettings = null;
    showText(byId('mode-feedback'), 'Saving…');
    try {
      const pending = await writeSettings('/api/settings', changes);
      if (pending) awaitingSettings = changes;
      showText(byId('mode-feedback'), pending ? 'Settings saved. Waiting for the camera to apply them.' : 'Settings saved.');
    } catch (error) {
      if (error.status === 401) { signInAgain(); return; }
      if (error.status === 403) editable = false;
      settingsReadAt = 0;
      showText(byId('mode-feedback'), 'Could not save the settings. Try again.');
    } finally { endAction(); }
  });

  byId('sign-out').addEventListener('click', async () => {
    if (action) return;
    if (viewingHistory) playback.stop();
    beginAction('logout');
    showText(byId('session-feedback'), '');
    try {
      await audio.stop();
      await api('/api/logout', {body: {}, read: 'none'});
      // Also forget the local key if the server session already expired.
      try { indexedDB.deleteDatabase('camera-device'); } catch { /* Storage unavailable. */ }
      signInAgain();
    } catch (error) {
      if (error.status === 401) { signInAgain(); return; }
      if (viewingHistory) playback.start();
      showText(byId('session-feedback'), 'Could not sign out. Check your connection, then try again.');
      endAction();
    }
  });

  function pauseView() {
    stopPolling();
    status = null;
    editable = false;
    render();
  }
  function selectView(historyMode) {
    closeFullscreen();
    viewingHistory = historyMode;
    pageActive = !historyMode;
    byId('view-live').setAttribute('aria-pressed', String(!historyMode));
    byId('view-playback').setAttribute('aria-pressed', String(historyMode));
    byId('live-panel').hidden = historyMode;
    byId('playback-panel').hidden = !historyMode;
    const heading = cameraText(historyMode ? 'Playback' : 'Live view');
    byId('view-title').textContent = heading;
    document.title = heading + ' · ' + cameraText('Home camera');
    if (historyMode) {
      showControls(false);
      audio.stop();
      pauseView();
      playback.start();
    } else {
      playback.stop();
      settingsReadAt = 0;
      startPolling();
    }
  }
  function switchView(historyMode) {
    if (viewingHistory === historyMode || leaving) return;
    // Preserve a bookmark for the selected mode without loading a new page.
    history.replaceState(null, '', historyMode ? '/playback' : '/');
    selectView(historyMode);
  }
  byId('view-live').addEventListener('click', () => switchView(false));
  byId('view-playback').addEventListener('click', () => switchView(true));
  byId('see-recordings').addEventListener('click', () => {
    switchView(true);
    byId('view-playback').focus();
  });
  document.addEventListener('visibilitychange', () => {
    if (viewingHistory) {
      if (document.hidden) playback.pause();
      else playback.refresh();
    } else if (document.hidden) pauseView();
    else { settingsReadAt = 0; startPolling(); }
  });
  window.addEventListener('offline', () => { online = false; render(); });
  window.addEventListener('online', () => { online = true; render(); });
  window.addEventListener('pagehide', () => {
    closeFullscreen();
    pageActive = false;
    playback.stop();
    pauseView();
  });
  window.addEventListener('pageshow', () => {
    if (viewingHistory) playback.start();
    else if (!pageActive) {
      pageActive = true;
      settingsReadAt = 0;
      startPolling();
    }
  });
  selectView(viewingHistory);
}

if (byId('login-form')) loginPage();
else if (byId('surface')) viewerPage();
