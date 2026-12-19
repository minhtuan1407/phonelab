'use strict';

// One recording may span many small MP4s. Ignore sub-second clock jitter
// at file boundaries, but never continue silently across a recording gap.
function recordingIndex(clips, checked) {
  const minute = 60000, hour = 60 * minute, day = 24 * hour;
  const vietnam = 7 * hour;
  const midnight = checked - (checked + vietnam) % day;
  const finish = clip => clip.start + clip.duration;
  const hourOf = time => time - time % hour;
  const clock = time => new Date(time + vietnam).toISOString().slice(11, 19);
  const dayName = time => cameraText(time < midnight ? 'Yesterday' : 'Today');
  const date = time => {
    const iso = new Date(time + vietnam).toISOString();
    return iso.slice(8, 10) + '/' + iso.slice(5, 7);
  };
  const continuous = (a, b) => b.start - finish(a) <= 2000;
  const periods = [];
  for (const clip of clips) {
    let start = clip.start;
    while (start < finish(clip)) {
      const boundary = hourOf(start) + hour;
      const end = Math.min(finish(clip), boundary);
      const last = periods.at(-1);
      if (last && start - last.end <= 2000 && hourOf(last.start) === hourOf(start)) {
        last.end = Math.max(last.end, end);
      } else {
        periods.push({start, end});
      }
      start = end;
    }
  }

  function locate(time) {
    // Return the real recording time. A missing interval is never filled
    // with the previous frame or with an unrelated later video.
    let before = null;
    for (const clip of clips) {
      if (clip.start > time) {
        if (before && continuous(before, clip)) return {clip, time: clip.start};
        return {before, after: clip};
      }
      if (time < finish(clip)) return {clip, time};
      before = clip;
    }
    return {before};
  }
  return {minute, hour, day, midnight, finish, hourOf, clock, dayName, date, continuous, periods, locate};
}

function createPlayback(closeFullscreen) {
  const el = id => document.getElementById(id);
  const video = el('recording');
  const watch = el('watch');
  const slider = el('seek');
  const vi = document.documentElement.lang === 'vi';
  const text = (vn, en) => vi ? vn : en;
  let clips = [], selected, index, hourStart, gapAt = null;
  let active = false, request = null, timer = 0, loadTimer = 0;
  let scrubbing = false, selectedPeriod = null, listKey = '', pendingTime = null;
  const position = () => gapAt ?? Math.min(index.finish(selected) - 1,
    selected.start + (pendingTime ?? video.currentTime) * 1000);

  function guide(message = '', links = []) {
    el('guidance-box').hidden = !message;
    el('guidance').textContent = message;
    for (const [i, id] of ['previous', 'next'].entries()) {
      const button = el(id);
      const clip = links[i];
      button.hidden = !clip;
      button.onclick = clip ? () => seek(clip.start) : null;
      button.textContent = clip ? text('Xem lúc ', 'Watch at ') + index.clock(clip.start) +
        (clip.start < index.midnight ? text(' hôm qua', ' yesterday') : '') : '';
    }
  }

  function updateTransport() {
    const running = !video.paused && !video.ended;
    const missing = gapAt !== null;
    const label = running ? 'Pause' : video.ended ? 'Play again' : 'Play';
    watch.dataset.playing = String(running);
    watch.classList.toggle('missing', missing);
    el('play-label').textContent = cameraText(label);
    el('picture-play').setAttribute('aria-label', cameraText(running ? 'Pause video' : 'Play video'));
    el('picture-play').hidden = missing;
    el('play').disabled = missing;
    el('rewind').disabled = missing || !selected || position() <= clips[0].start;
    el('forward').disabled = missing || !selected || position() >= index.finish(clips.at(-1)) - 1;
    el('sound').hidden = missing || !selected?.audio;
    el('sound').dataset.muted = String(video.muted);
    el('sound').setAttribute('aria-label', cameraText(video.muted ? 'Unmute' : 'Mute'));
    el('silent').hidden = missing || !!selected?.audio;
  }

  function hourTrack(time) {
    hourStart = index.hourOf(time);
    const spans = [];
    for (const period of index.periods) {
      if (index.hourOf(period.start) !== hourStart) continue;
      const rect = document.createElementNS('http://www.w3.org/2000/svg', 'rect');
      rect.setAttribute('x', (period.start - hourStart) / 1000);
      rect.setAttribute('width', (period.end - period.start) / 1000);
      rect.setAttribute('height', '20');
      spans.push(rect);
    }
    el('coverage').replaceChildren(...spans);
    document.querySelectorAll('.ticks span').forEach((tick, i) => {
      tick.textContent = index.clock(hourStart + i * 20 * index.minute).slice(0, 5);
    });
    el('day-label').textContent = index.dayName(time) + ' · ' + index.date(time);
  }

  function setPosition(force = false) {
    if (!selected || scrubbing) return;
    const time = position();
    if (force || hourStart !== index.hourOf(time)) hourTrack(time);
    const clock = index.clock(time);
    const caption = index.dayName(time) + ' · ' + clock;
    if (el('when').textContent !== caption) el('when').textContent = caption;
    slider.value = Math.floor((time - hourStart) / 1000);
    slider.setAttribute('aria-valuetext', caption);
    if (!selectedPeriod || time < selectedPeriod.start || time >= selectedPeriod.end || gapAt !== null) {
      selectedPeriod?.button.removeAttribute('aria-current');
      selectedPeriod = gapAt === null ? index.periods.find(p => time >= p.start && time < p.end) : null;
      selectedPeriod?.button.setAttribute('aria-current', 'true');
    }
    updateTransport();
  }

  // Stable rows preserve keyboard focus and scroll position during index polls.
  function renderPeriods() {
    const list = el('period-list');
    const key = index.midnight + ':' + index.periods.map(p => p.start).join(',');
    const same = listKey === key;
    const focus = document.activeElement?.dataset.period;
    listKey = key;
    selectedPeriod = null;
    const rows = index.periods.slice().reverse().map((p, i) => {
      const button = same ? list.children[i] : document.createElement('button');
      if (!same) {
        button.type = 'button';
        button.dataset.period = p.start;
        button.append(document.createElement('span'), document.createElement('strong'));
        button.onclick = () => {
          seek(p.start);
          el('play').focus({preventScroll:true});
          showPlayer();
        };
      }
      button.firstElementChild.textContent = index.dayName(p.start);
      const start = index.clock(p.start), end = index.clock(p.end);
      const short = start.slice(0, 5) === end.slice(0, 5);
      button.lastElementChild.textContent = (short ? start : start.slice(0, 5)) + ' – ' + (short ? end : end.slice(0, 5));
      button.removeAttribute('aria-current');
      p.button = button;
      return button;
    });
    if (!same) {
      list.replaceChildren(...rows);
      if (focus) rows.find(row => row.dataset.period === focus)?.focus({preventScroll:true});
    }
  }

  function play() {
    if (!active || document.hidden) return;
    const clip = selected;
    video.play().catch(error => {
      if (!active || selected !== clip || error.name === 'AbortError') return;
      if (error.name === 'NotAllowedError') guide(text('Bấm Phát để xem.', 'Press Play to watch.'));
      else mediaError();
      updateTransport();
    });
  }
  function togglePlay() {
    if (!selected || gapAt !== null) return;
    if (video.paused || video.ended) {
      guide();
      play();
    } else video.pause();
  }

  function choose(clip, autoplay = true, at = clip.start) {
    const changed = selected?.name !== clip.name || video.error;
    loading(false);
    gapAt = null;
    scrubbing = false;
    selected = clip;
    guide();
    el('retry').hidden = true;
    if (changed) video.src = '/api/history/' + clip.name;
    const seconds = Math.max(0, (at - clip.start) / 1000);
    // Some mobile browsers defer a requested seek until metadata arrives.
    pendingTime = video.readyState < 1 ? seconds : null;
    if (seconds || !changed) video.currentTime = seconds;
    setPosition(true);
    if (autoplay) play();
    else video.pause();
  }

  function gap(time, match) {
    guide(text('Không có video lúc ', 'No recording at ') + index.clock(time) + '.', [match.before, match.after]);
  }
  // Scroll just the list after an explicit jump. Playback and index updates
  // must leave it alone while the viewer browses another hour.
  function revealPeriod() {
    if (!selectedPeriod) return;
    const list = el('period-list');
    const row = selectedPeriod.button.getBoundingClientRect();
    const box = list.getBoundingClientRect();
    if (row.top < box.top || row.bottom > box.bottom) {
      list.scrollTop += row.top - box.top - (box.height - row.height) / 2;
    }
  }
  function seek(time) {
    const match = index.locate(time);
    if (match.clip) {
      choose(match.clip, true, match.time);
      revealPeriod();
      return;
    }
    video.pause();
    gapAt = time;
    setPosition(true);
    gap(time, match);
  }
  function skip(seconds) {
    if (!selected || gapAt !== null) return;
    const target = Math.min(index.finish(clips.at(-1)) - 100, Math.max(clips[0].start, position() + seconds * 1000));
    seek(target);
  }

  el('play').onclick = el('picture-play').onclick = togglePlay;
  el('rewind').onclick = () => skip(-10);
  el('forward').onclick = () => skip(10);
  el('sound').onclick = () => { video.muted = !video.muted; };
  function latest(autoplay) {
    // A stop for cooling can leave a very short final file. Include up to a
    // minute of immediately preceding footage, without crossing a gap.
    const start = index.finish(clips.at(-1)) - index.minute;
    let i = clips.length - 1;
    while (i > 0 && start < clips[i].start && start < index.finish(clips[i - 1]) &&
           index.continuous(clips[i - 1], clips[i])) i--;
    choose(clips[i], autoplay, Math.max(start, clips[i].start));
  }
  el('latest').onclick = () => {
    latest(true);
    revealPeriod();
    showPlayer();
  };
  el('pick-time').onclick = () => {
    const form = el('search');
    form.hidden = !form.hidden;
    el('pick-time').setAttribute('aria-expanded', String(!form.hidden));
    if (!form.hidden) {
      el('clock').value = index.clock(position()).slice(0, 5);
      el('day').value = position() < index.midnight ? '1' : '0';
    }
  };
  function searchFor(time) {
    seek(time);
    el('search').hidden = true;
    el('pick-time').setAttribute('aria-expanded', 'false');
    el('pick-time').focus({preventScroll:true});
    showPlayer();
  }
  function showPlayer() {
    if (watch.getBoundingClientRect().top < document.querySelector('.view-switch').offsetHeight) {
      document.querySelector('.viewer').scrollIntoView({block:'start'});
    }
  }
  function updatePresets(checked) {
    const buttons = [...document.querySelectorAll('[data-minutes]')];
    for (const button of buttons) {
      const target = checked - Number(button.dataset.minutes) * index.minute;
      button.hidden = !index.locate(target).clip;
      button.onclick = button.hidden ? null : () => searchFor(target);
    }
    el('presets').hidden = buttons.every(button => button.hidden);
  }
  el('search').onsubmit = event => {
    event.preventDefault();
    const [hour, min] = el('clock').value.split(':').map(Number);
    const start = index.midnight - Number(el('day').value) * index.day + hour * index.hour + min * index.minute;
    // A recording may start a few seconds into the requested minute.
    const match = index.locate(start);
    searchFor(!match.clip && match.after?.start < start + index.minute ? match.after.start : start);
  };
  const scrubTime = () => hourStart + Number(slider.value) * 1000;
  slider.oninput = () => {
    scrubbing = true;
    video.pause();
    el('day-label').textContent = index.dayName(scrubTime()) + ' · ' + index.clock(scrubTime());
    slider.setAttribute('aria-valuetext', el('day-label').textContent);
  };
  slider.onchange = () => {
    scrubbing = false;
    seek(scrubTime());
  };
  slider.onpointercancel = slider.onblur = () => {
    if (scrubbing) {
      scrubbing = false;
      setPosition(true);
    }
  };
  video.onloadedmetadata = () => {
    if (selected && pendingTime !== null) {
      if (Math.abs(video.currentTime - pendingTime) > .1) video.currentTime = pendingTime;
      pendingTime = null;
      setPosition();
    }
  };
  video.ontimeupdate = () => setPosition();
  video.onvolumechange = video.onplay = updateTransport;
  video.onpause = () => {
    loading(false);
    updateTransport();
  };
  video.onended = () => {
    if (!active || document.hidden || !selected || !video.ended || gapAt !== null) return;
    const next = clips[clips.indexOf(selected) + 1];
    if (!next) return guide(text('Đã xem hết video đã ghi.', 'End of available recordings.'));
    if (!index.continuous(selected, next)) {
      guide(text('Camera đã ngừng ghi một lúc.', 'There is a gap in recording.'), [null, next]);
      return;
    }
    choose(next);
  };
  function loading(wait) {
    clearTimeout(loadTimer);
    watch.classList.remove('buffering');
    if (wait) loadTimer = setTimeout(() => watch.classList.add('buffering'), 750);
  }
  video.onwaiting = () => loading(true);
  video.onplaying = video.oncanplay = () => loading(false);
  function mediaError() {
    if (!active || !video.hasAttribute('src')) return;
    loading(false);
    guide(text('Chưa mở được video. Bấm “Thử lại”.', 'Could not open this recording. Try again.'));
    el('retry').hidden = false;
  }
  video.onerror = mediaError;

  function clearPlayer() {
    closeFullscreen();
    loading(false);
    selected = index = selectedPeriod = gapAt = pendingTime = null;
    video.pause();
    video.removeAttribute('src');
    video.load();
    clips = [];
    listKey = '';
    scrubbing = false;
    el('coverage').replaceChildren();
    el('period-list').replaceChildren();
    el('when').textContent = el('day-label').textContent = el('clock').value = '';
    document.querySelectorAll('.ticks span').forEach(tick => { tick.textContent = ''; });
    slider.removeAttribute('aria-valuetext');
    slider.value = 0;
    el('day').value = '0';
    el('search').hidden = true;
    el('pick-time').setAttribute('aria-expanded', 'false');
    guide();
    el('player').hidden = true;
    el('playback-panel').append(el('history-status'));
    el('presets').hidden = true;
    for (const button of el('presets').children) {
      button.hidden = true;
      button.onclick = null;
    }
  }
  const states = {
    recording: text('Camera đang ghi hình.', 'Recording to HDD.'),
    offline: text('Chưa kết nối được ổ cứng.', 'HDD disconnected or unavailable.'),
    off: text('Đã tắt ghi hình.', 'Recording is off.'),
    cooling: text('Camera sẽ ghi tiếp khi máy nguội.', 'Recording will resume after the phone cools.'),
    full: text('Ổ cứng sắp đầy. Camera tạm ngừng ghi.', 'Recording paused to reserve free disk space.'),
    starting: text('Đang bắt đầu ghi hình…', 'Starting the recorder…'),
    paused: text('Camera đang tạm ngừng ghi.', 'Recording is paused.'),
  };
  function applyIndex(data, retry) {
    clips = data.items || [];
    index = recordingIndex(clips, data.checked);
    el('history-login').hidden = true;
    let status = states[data.state] || states.starting;
    if (!vi && data.state === 'recording') {
      status += ' ' + data.fps.toFixed(1) + ' fps · ' + (data.audio ? 'Audio on' : 'Waiting for audio');
    }
    if (!clips.length) {
      clearPlayer();
      status += text(' Chưa có video để xem lại.', ' No recordings yet.');
    } else {
      const lastTime = index.finish(clips.at(-1));
      if (data.checked - lastTime > 2 * index.minute) {
        status = text('Video mới nhất kết thúc lúc ', 'Latest recording ends at ') + index.clock(lastTime) +
          (lastTime < index.midnight ? ' ' + index.dayName(lastTime).toLowerCase() : '') + '. ' + status;
      }
      el('player').hidden = false;
      if (el('history-status').parentElement !== watch) watch.append(el('history-status'));
      updatePresets(data.checked);
      renderPeriods();
      const current = clips.find(c => c.name === selected?.name);
      if (!current) latest(false);
      else if (retry) choose(current, false, gapAt === null ? position() : current.start);
      else {
        selected = current;
        setPosition(true);
        if (gapAt !== null && !scrubbing) {
          const match = index.locate(gapAt);
          if (match.clip) choose(match.clip, false, match.time);
          else gap(gapAt, match);
        }
      }
    }
    if (el('recorder').textContent !== status) el('recorder').textContent = status;
    el('recorder').dataset.state = data.state;
    el('retry').hidden = !!clips.length && !video.error;
  }
  async function refresh(retry = false) {
    if (!active || request || document.hidden) return;
    const controller = new AbortController();
    request = controller;
    const timeout = setTimeout(() => controller.abort(), 10000);
    try {
      const res = await fetch('/api/history', {cache:'no-store', signal:controller.signal});
      if (request !== controller) return;
      if (res.status === 401 || res.status === 403) {
        clearPlayer();
        clearInterval(timer);
        el('recorder').textContent = cameraText('Sign in to watch recordings with sound.');
        el('recorder').dataset.state = 'locked';
        el('history-login').hidden = false;
        el('retry').hidden = true;
        return;
      }
      if (!res.ok) throw Error();
      const data = await res.json();
      if (request !== controller) return;
      applyIndex(data, retry);
    } catch {
      if (request !== controller) return;
      el('recorder').textContent = text('Chưa tải được danh sách video.', 'Recordings unavailable.');
      el('recorder').dataset.state = 'error';
      el('retry').hidden = false;
    } finally {
      clearTimeout(timeout);
      if (request === controller) request = null;
    }
  }
  el('retry').onclick = () => refresh(true);
  function start() {
    if (active) return;
    active = true;
    el('recorder').textContent = cameraText('Looking for recordings…');
    el('recorder').dataset.state = 'loading';
    el('retry').hidden = true;
    el('history-login').hidden = true;
    timer = setInterval(refresh, 15000);
    refresh();
  }
  function stop() {
    if (!active) return;
    active = false;
    clearInterval(timer);
    request?.abort();
    request = null;
    clearPlayer();
    el('recorder').textContent = '';
  }
  return {start, stop, refresh, pause: () => video.pause()};
}
