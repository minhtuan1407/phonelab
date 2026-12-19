package net.homelab.vsmartcamera;

import android.Manifest;
import android.content.Context;
import android.content.pm.PackageManager;
import android.media.AudioAttributes;
import android.media.AudioDeviceInfo;
import android.media.AudioFormat;
import android.media.AudioManager;
import android.media.AudioRecord;
import android.media.AudioRecordingConfiguration;
import android.media.AudioRouting;
import android.media.AudioTrack;
import android.media.MediaRecorder;
import android.media.audiofx.AcousticEchoCanceler;
import android.media.audiofx.AudioEffect;
import android.os.SystemClock;
import android.util.Log;
import java.util.List;
import java.util.concurrent.atomic.AtomicLong;

/** The foreground service opens each native handle on the live audio worker, only on demand. */
final class HandsetAudio implements LiveAudio.Devices {
    private static final int PCM = AudioFormat.ENCODING_PCM_16BIT;
    private static final int INPUT = 0, OUTPUT = 1;
    private final long[] nextWarning = new long[2];
    private final Context app;

    HandsetAudio(Context context) { app = context.getApplicationContext(); }

    @Override public boolean canRecord() {
        boolean granted = app.checkSelfPermission(Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED;
        if (!granted) warn(INPUT, "Microphone permission is missing");
        return granted;
    }

    private void warn(int side, String reason) {
        long time = SystemClock.elapsedRealtime();
        if (time >= nextWarning[side]) {
            nextWarning[side] = time + 60000;
            Log.w("VsmartCamera", reason);
        }
    }

    private IllegalStateException unavailable(int side, String reason) {
        warn(side, reason);
        return new IllegalStateException(reason);
    }

    private AudioDeviceInfo device(int direction, int type) {
        AudioManager manager = app.getSystemService(AudioManager.class);
        if (manager != null) {
            for (AudioDeviceInfo device : manager.getDevices(direction)) {
                if (device.getType() == type) return device;
            }
        }
        throw direction == AudioManager.GET_DEVICES_INPUTS ? unavailable(INPUT, "Built-in microphone unavailable")
                : unavailable(OUTPUT, "Built-in speaker unavailable");
    }

    private static AudioFormat format(int channel) {
        return new AudioFormat.Builder().setEncoding(PCM).setSampleRate(LiveAudio.RATE).setChannelMask(channel).build();
    }

    @Override public LiveAudio.Microphone openMicrophone(boolean call) {
        try {
            if (call) {
                try {
                    return startMicrophone(MediaRecorder.AudioSource.VOICE_COMMUNICATION, true);
                } catch (IllegalStateException | IllegalArgumentException | UnsupportedOperationException unsupported) {
                    warn(INPUT, "Communication input unavailable, trying the built-in microphone");
                }
            }
            return startMicrophone(MediaRecorder.AudioSource.MIC, call);
        } catch (RuntimeException failed) {
            warn(INPUT, "Cannot start phone microphone (" + failed.getClass().getSimpleName() + ")");
            throw failed;
        }
    }

    private LiveAudio.Microphone startMicrophone(int source, boolean call) {
        AudioDeviceInfo input = device(AudioManager.GET_DEVICES_INPUTS, AudioDeviceInfo.TYPE_BUILTIN_MIC);
        int channel = AudioFormat.CHANNEL_IN_MONO;
        int minimum = AudioRecord.getMinBufferSize(LiveAudio.RATE, channel, PCM);
        if (minimum <= 0) throw unavailable(INPUT, "Microphone format unavailable");
        AudioRecord record = new AudioRecord.Builder().setAudioSource(source)
                .setAudioFormat(format(channel)).setBufferSizeInBytes(Math.max(minimum, CameraBroker.PCM_BYTES)).build();
        AtomicLong version = new AtomicLong();
        AudioRouting.OnRoutingChangedListener routing = ignored -> version.incrementAndGet();
        AudioManager.AudioRecordingCallback changes = new AudioManager.AudioRecordingCallback() {
            @Override public void onRecordingConfigChanged(List<AudioRecordingConfiguration> configs) {
                version.incrementAndGet();
            }
        };
        AcousticEchoCanceler echo = call ? enableEchoCancellation(record) : null;
        boolean ready = false;
        try {
            if (record.getState() != AudioRecord.STATE_INITIALIZED || !record.setPreferredDevice(input)) {
                throw unavailable(INPUT, "Microphone route unavailable");
            }
            record.addOnRoutingChangedListener(routing, null);
            record.registerAudioRecordingCallback(Runnable::run, changes);
            record.startRecording();
            if (record.getRecordingState() != AudioRecord.RECORDSTATE_RECORDING) {
                throw unavailable(INPUT, "Microphone did not start");
            }
            ready = true;
        } finally {
            if (!ready) closeMicrophone(record, routing, changes, echo);
        }
        return new LiveAudio.Microphone() {
            public long routeVersion() { return version.get(); }
            public boolean confirmed() {
                AudioRecordingConfiguration config = record.getActiveRecordingConfiguration();
                AudioDeviceInfo actual = record.getRoutedDevice();
                if (actual == null && config != null) actual = config.getAudioDevice();
                if ((config != null && config.isClientSilenced()) ||
                        (actual != null && actual.getType() != AudioDeviceInfo.TYPE_BUILTIN_MIC)) {
                    throw unavailable(INPUT, "Android silenced or rerouted the phone microphone");
                }
                return config != null && actual != null && record.getRecordingState() == AudioRecord.RECORDSTATE_RECORDING;
            }
            public int read(short[] buffer, int offset) {
                int count = record.read(buffer, offset, buffer.length - offset, AudioRecord.READ_NON_BLOCKING);
                if (count < 0) warn(INPUT, "Phone microphone read failed (" + count + ")");
                return count;
            }
            public void close() { closeMicrophone(record, routing, changes, echo); }
        };
    }

    private AcousticEchoCanceler enableEchoCancellation(AudioRecord record) {
        AcousticEchoCanceler echo = null;
        try {
            if (!AcousticEchoCanceler.isAvailable()) return null;
            echo = AcousticEchoCanceler.create(record.getAudioSessionId());
            // Some phones already enable the effect for VOICE_COMMUNICATION.
            if (echo != null && (echo.getEnabled() || echo.setEnabled(true) == AudioEffect.SUCCESS)) return echo;
        } catch (RuntimeException unavailable) {
            warn(INPUT, "Android echo cancellation unavailable on this recording session");
        }
        if (echo != null) {
            try { echo.release(); } catch (RuntimeException ignored) { }
        }
        return null;
    }

    private static void closeMicrophone(AudioRecord record, AudioRouting.OnRoutingChangedListener routing,
            AudioManager.AudioRecordingCallback changes, AcousticEchoCanceler echo) {
        try { record.unregisterAudioRecordingCallback(changes); } catch (RuntimeException ignored) { }
        try { record.removeOnRoutingChangedListener(routing); } catch (RuntimeException ignored) { }
        try {
            if (record.getRecordingState() == AudioRecord.RECORDSTATE_RECORDING) record.stop();
        } finally {
            try {
                if (echo != null) echo.release();
            } finally { record.release(); }
        }
    }

    @Override public LiveAudio.Speaker openSpeaker() {
        try {
            return startSpeaker();
        } catch (RuntimeException failed) {
            warn(OUTPUT, "Cannot start phone speaker (" + failed.getClass().getSimpleName() + ")");
            throw failed;
        }
    }

    private LiveAudio.Speaker startSpeaker() {
        AudioDeviceInfo output = device(AudioManager.GET_DEVICES_OUTPUTS, AudioDeviceInfo.TYPE_BUILTIN_SPEAKER);
        int channel = AudioFormat.CHANNEL_OUT_MONO;
        int minimum = AudioTrack.getMinBufferSize(LiveAudio.RATE, channel, PCM);
        int bufferBytes = 2 * LiveAudio.SPEAKER_FRAMES;
        if (minimum <= 0 || minimum > bufferBytes) throw unavailable(OUTPUT, "Live speaker format unavailable");
        // Prefer this track's built-in speaker without changing the system audio mode or volume.
        AudioAttributes speech = new AudioAttributes.Builder().setUsage(AudioAttributes.USAGE_MEDIA)
                .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH).build();
        AudioTrack track = new AudioTrack.Builder().setAudioAttributes(speech).setAudioFormat(format(channel))
                .setTransferMode(AudioTrack.MODE_STREAM).setBufferSizeInBytes(bufferBytes).build();
        boolean ready = false;
        try {
            if (track.getState() != AudioTrack.STATE_INITIALIZED || !track.setPreferredDevice(output)) {
                throw unavailable(OUTPUT, "Speaker route unavailable");
            }
            // On Android 10 the effective write buffer also sets the threshold after an underrun.
            // Start on one 200 ms packet, then use both packets of capacity once playback advances.
            track.setBufferSizeInFrames(LiveAudio.SAMPLES);
            track.play();
            ready = true;
        } finally {
            if (!ready) track.release();
        }
        return new LiveAudio.Speaker() {
            private boolean priming = true;
            private int primeHead = track.getPlaybackHeadPosition(), seenUnderruns = track.getUnderrunCount();

            public int write(short[] data, int offset) {
                int head = track.getPlaybackHeadPosition();
                int misses = track.getUnderrunCount();
                if (misses != seenUnderruns) {
                    seenUnderruns = misses;
                    primeHead = head;
                    if (!priming) track.setBufferSizeInFrames(LiveAudio.SAMPLES);
                    priming = true;
                } else if (priming && head != primeHead) {
                    track.setBufferSizeInFrames(LiveAudio.SPEAKER_FRAMES);
                    priming = false;
                }
                int count = track.write(data, offset, data.length - offset, AudioTrack.WRITE_NON_BLOCKING);
                if (count < 0) warn(OUTPUT, "Phone speaker write failed (" + count + ")");
                return count;
            }
            public long playedFrames() { return Integer.toUnsignedLong(track.getPlaybackHeadPosition()); }
            public int underruns() { return track.getUnderrunCount(); }
            public int primingFrames() { return track.getBufferSizeInFrames(); }
            public String route() {
                AudioDeviceInfo actual = track.getRoutedDevice();
                if (actual == null) return "pending";
                if (actual.getType() != AudioDeviceInfo.TYPE_BUILTIN_SPEAKER) {
                    throw unavailable(OUTPUT, "Android routed speech away from the phone speaker");
                }
                return "speaker";
            }
            public void finish(boolean pendingSpeech) {
                if (pendingSpeech && (priming || track.getUnderrunCount() != seenUnderruns)) {
                    // A short final utterance can fall below the mixer start threshold.
                    // Append silence once, after the speech, before the bounded streaming drain.
                    int frames = Math.min(track.getBufferSizeInFrames(), LiveAudio.SPEAKER_FRAMES);
                    track.write(new short[frames], 0, frames, AudioTrack.WRITE_NON_BLOCKING);
                }
                track.stop();
            }
            public void close() {
                try {
                    if (track.getPlayState() == AudioTrack.PLAYSTATE_PLAYING) track.pause();
                    track.flush();
                } finally { track.release(); }
            }
        };
    }
}
