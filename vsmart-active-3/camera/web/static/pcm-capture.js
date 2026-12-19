'use strict';

class CameraPcmCapture extends AudioWorkletProcessor {
  constructor() {
    super();
    this.ratio = sampleRate / 16000;
    this.remaining = this.ratio;
    this.sum = 0;
    this.block = new DataView(new ArrayBuffer(6400));
    this.offset = 0;
    this.inFlight = false;
    this.pending = [];
    this.nextInputFrame = null;
    this.port.onmessage = () => { this.inFlight = false; this.sendNext(); };
  }

  sendNext() {
    if (this.inFlight) return;
    while (this.pending.length && currentTime > this.pending[0].freshUntil) this.pending.shift();
    if (!this.pending.length) return;
    const blocks = this.pending.splice(0, 2);
    this.inFlight = true;
    this.port.postMessage(blocks, blocks.map(block => block.pcm));
  }

  writeSample(sample) {
    const clipped = Math.max(-1, Math.min(1, sample));
    this.block.setInt16(this.offset, Math.round(clipped * (clipped < 0 ? 32768 : 32767)), true);
    this.offset += 2;
    if (this.offset < this.block.byteLength) return;
    this.offset = 0;
    // A slow network can hold one POST and two recent blocks. Discard older speech.
    if (this.pending.length === 2) this.pending.shift();
    this.pending.push({pcm: this.block.buffer, freshUntil: currentTime + 0.5});
    this.block = new DataView(new ArrayBuffer(6400));
    this.sendNext();
  }

  process(inputs) {
    const mono = inputs[0][0];
    if (!mono) return true;
    if (this.nextInputFrame !== null && this.nextInputFrame !== currentFrame) {
      // A disconnected input breaks continuity. Start a fresh 200 ms block.
      this.pending.length = 0;
      this.offset = 0;
      this.sum = 0;
      this.remaining = this.ratio;
    }
    this.nextInputFrame = currentFrame + mono.length;
    // Average the exact input interval of each 16 kHz sample, including across render quanta.
    for (let i = 0; i < mono.length; i++) {
      let weight = 1;
      while (weight >= this.remaining) {
        this.sum += mono[i] * this.remaining;
        this.writeSample(this.sum / this.ratio);
        weight -= this.remaining;
        this.remaining = this.ratio;
        this.sum = 0;
      }
      this.sum += mono[i] * weight;
      this.remaining -= weight;
    }
    return true;
  }
}

registerProcessor('camera-pcm-capture', CameraPcmCapture);
