'use strict';

const cameraVideoLimit = 2 * 1024 * 1024;
class CameraVideoFormatError extends Error {}

function cameraVideoSupported() {
  return location.protocol === 'https:' && window.isSecureContext &&
    typeof window.VideoDecoder?.isConfigSupported === 'function' && typeof window.EncodedVideoChunk === 'function';
}

function cameraKeyCodec(unit) {
  let codec, pps = false, idr = false;
  // Annex B permits both three- and four-byte start codes. The last three bytes match either.
  for (let i = 2; i + 1 < unit.length; i++) {
    if (unit[i] !== 1 || unit[i - 1] !== 0 || unit[i - 2] !== 0) continue;
    const type = unit[i + 1] & 31;
    if (type === 7 && i + 4 < unit.length) {
      codec = 'avc1.' + Array.from(unit.subarray(i + 2, i + 5), b => b.toString(16).padStart(2, '0')).join('');
    }
    if (type === 8) pps = true;
    if (type === 5) idr = true;
    if (codec && pps && idr) return codec;
  }
  throw new CameraVideoFormatError('Missing AVC key picture or parameter sets');
}

function parseCameraVideo(bytes) {
  if (bytes.length < 16 || bytes.length > cameraVideoLimit) throw new CameraVideoFormatError('Invalid video size');
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const sequence = view.getUint32(0);
  if (!sequence) throw new CameraVideoFormatError('Missing video sequence');
  const units = [];
  let previous = -1;
  for (let pos = 4; pos < bytes.length;) {
    if (pos + 8 > bytes.length || units.length >= 150) throw new CameraVideoFormatError('Invalid video group');
    const size = view.getUint32(pos), pts = view.getUint32(pos + 4);
    pos += 8;
    if (size < 4 || size > bytes.length - pos || (!units.length && pts !== 0) || pts <= previous || pts > 2000000) {
      throw new CameraVideoFormatError('Invalid video access unit');
    }
    const data = bytes.subarray(pos, pos + size);
    if (data[0] !== 0 || data[1] !== 0 || !(data[2] === 1 || (data[2] === 0 && data[3] === 1 && size > 4))) {
      throw new CameraVideoFormatError('Expected Annex B');
    }
    units.push({pts, data});
    previous = pts;
    pos += size;
  }
  return {sequence, codec: cameraKeyCodec(units[0].data), units};
}

async function readCameraVideo(response) {
  const type = response.headers.get('Content-Type')?.split(';')[0].trim().toLowerCase();
  const declared = response.headers.get('Content-Length');
  if (type !== 'application/octet-stream' || !response.body || (declared !== null && Number(declared) > cameraVideoLimit)) {
    await response.body?.cancel();
    throw new CameraVideoFormatError('Invalid video response');
  }
  // Bound the decoded HTTP body even when the transfer uses chunked or compressed encoding.
  const size = declared !== null && !response.headers.get('Content-Encoding') ? Number(declared) : cameraVideoLimit;
  if (!Number.isInteger(size) || size <= 0 || size > cameraVideoLimit) {
    await response.body.cancel();
    throw new CameraVideoFormatError('Invalid video length');
  }
  const bytes = new Uint8Array(size);
  const reader = response.body.getReader();
  let used = 0;
  try {
    for (;;) {
      const {done, value} = await reader.read();
      if (done) break;
      if (value.length > bytes.length - used) throw new CameraVideoFormatError('Video response too large');
      bytes.set(value, used);
      used += value.length;
    }
  } catch (error) {
    await reader.cancel().catch(() => {});
    throw error;
  } finally {
    reader.releaseLock();
  }
  return parseCameraVideo(bytes.subarray(0, used));
}

// A player owns one capture generation. Compressed groups can arrive ahead of display.
// Submitting only the next 120 ms bounds decoder surfaces even on a 60 fps stream.
function createCameraVideoPlayer(rotation, requestedRate, onPicture, onError) {
  const canvas = document.createElement('canvas');
  const context = canvas.getContext('2d', {alpha: false});
  const angle = rotation * Math.PI / 180, cos = Math.cos(angle), sin = Math.sin(angle);
  const groups = [], ready = [];
  let decoder, codec, stopped = false, raf = 0, outstanding = 0, nextStart = 0, progressAt = 0;
  let sourceWidth = 0, sourceHeight = 0;

  function close() {
    stopped = true;
    cancelAnimationFrame(raf);
    if (decoder && decoder.state !== 'closed') decoder.close();
    for (const frame of ready) frame.close();
    ready.length = 0;
    groups.length = 0;
    canvas.remove();
    canvas.width = canvas.height = 0;
  }

  function fail() {
    if (stopped) return;
    close();
    onError();
  }

  function paint(frame) {
    const width = frame.displayWidth, height = frame.displayHeight;
    if (!context || width < 1 || height < 1 || width > 1280 || height > 1280 || width * height > 1280 * 720) {
      throw new CameraVideoFormatError('Invalid fast video dimensions');
    }
    if (sourceWidth !== width || sourceHeight !== height) {
      sourceWidth = width;
      sourceHeight = height;
      canvas.width = Math.ceil(Math.abs(width * cos) + Math.abs(height * sin) - 1e-8);
      canvas.height = Math.ceil(Math.abs(width * sin) + Math.abs(height * cos) - 1e-8);
      context.setTransform(cos, sin, -sin, cos, canvas.width / 2, canvas.height / 2);
    }
    context.drawImage(frame, -width / 2, -height / 2);
    onPicture(canvas);
  }

  function animate(frameTime = performance.now()) {
    raf = 0;
    if (stopped) return;
    const now = performance.now();
    const clock = Math.round(frameTime * 1000);
    try {
      // Keep small compositor scheduling variations from skipping every other frame at 60 Hz.
      while (ready.length > 1 && ready[0].timestamp < clock - 45000 && ready[1].timestamp <= clock) {
        ready.shift().close();
        outstanding--;
      }
      if (ready.length && ready[0].timestamp <= clock + 4000) {
        const frame = ready.shift();
        outstanding--;
        try { paint(frame); } finally { frame.close(); }
        progressAt = now;
      }
      while (groups.length && outstanding < 12) {
        const group = groups[0], unit = group.units[group.index];
        const timestamp = group.start + unit.pts;
        if (timestamp > clock + 120000) break;
        const type = group.index === 0 ? 'key' : 'delta';
        decoder.decode(new EncodedVideoChunk({type, timestamp, data: unit.data}));
        if (outstanding++ === 0) progressAt = now;
        if (++group.index === group.units.length) {
          groups.shift();
          // Every group starts with its own IDR, so implementations can release buffered trailing pictures.
          decoder.flush().catch(fail);
        }
      }
      if (outstanding && now - progressAt > 2500) { fail(); return; }
      if (groups.length || outstanding) raf = requestAnimationFrame(animate);
    } catch { fail(); }
  }

  async function enqueue(group) {
    if (stopped) return;
    if (!decoder) {
      // Omitting description selects Annex B. Each group's SPS supplies the actual profile and level.
      const config = {codec: group.codec, optimizeForLatency: true};
      const support = await VideoDecoder.isConfigSupported(config);
      if (stopped) return;
      if (!support.supported) throw new CameraVideoFormatError('Unsupported AVC profile');
      decoder = new VideoDecoder({output(frame) { if (stopped) frame.close(); else ready.push(frame); }, error: fail});
      decoder.configure(config);
      codec = group.codec;
    }
    if (group.codec !== codec || groups.length >= 3) throw new CameraVideoFormatError('Inconsistent video group');
    const last = group.units[group.units.length - 1].pts;
    const interval = group.units.length > 1 ? last / (group.units.length - 1) : 1000000 / requestedRate;
    const duration = Math.round(last + Math.min(200000, interval));
    const now = Math.round(performance.now() * 1000);
    // Start with one short jitter buffer, then join groups on the existing presentation clock.
    const start = nextStart ? Math.max(nextStart, now) : now + Math.min(450000, duration);
    nextStart = start + duration;
    groups.push({units: group.units, index: 0, start});
    if (!raf) animate();
  }

  function pullDelay() {
    if (groups.length >= 3) return 100;
    return Math.max(0, Math.min(250, nextStart / 1000 - performance.now() - 1400));
  }

  return {enqueue, pullDelay, close};
}
