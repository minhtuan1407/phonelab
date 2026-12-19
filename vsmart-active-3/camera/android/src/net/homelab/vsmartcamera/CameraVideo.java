package net.homelab.vsmartcamera;

import android.media.MediaCodec;
import android.media.MediaCodecInfo;
import android.media.MediaCodecList;
import android.media.MediaFormat;
import android.os.Bundle;
import android.os.Handler;
import android.os.SystemClock;
import android.view.Surface;
import java.io.IOException;
import java.nio.ByteBuffer;

/** One hardware encoder for a camera session. Media never leaves RAM through this adapter. */
final class CameraVideo implements AutoCloseable {
    static final int WIDTH = 1280, HEIGHT = 720;
    private static final String AVC = MediaFormat.MIMETYPE_VIDEO_AVC;
    interface Listener {
        void published(long time);
        void failed();
    }

    final VideoGop frames = new VideoGop();
    final Surface surface;
    private MediaCodec codec;
    private final Listener listener;
    private long nextSync;

    static String encoderFor(int fps) {
        for (MediaCodecInfo info : new MediaCodecList(MediaCodecList.REGULAR_CODECS).getCodecInfos()) {
            if (!info.isEncoder() || !info.isHardwareAccelerated() || info.isAlias()) continue;
            for (String type : info.getSupportedTypes()) {
                if (!AVC.equalsIgnoreCase(type)) continue;
                MediaCodecInfo.CodecCapabilities caps = info.getCapabilitiesForType(type);
                if (!caps.getVideoCapabilities().areSizeAndRateSupported(WIDTH, HEIGHT, fps)) continue;
                for (int color : caps.colorFormats) {
                    if (color == MediaCodecInfo.CodecCapabilities.COLOR_FormatSurface) return info.getName();
                }
            }
        }
        return null;
    }

    CameraVideo(String encoder, int fps, Handler handler, Listener listener) throws IOException {
        this.listener = listener;
        MediaFormat format = MediaFormat.createVideoFormat(AVC, WIDTH, HEIGHT);
        format.setInteger(MediaFormat.KEY_COLOR_FORMAT, MediaCodecInfo.CodecCapabilities.COLOR_FormatSurface);
        format.setInteger(MediaFormat.KEY_BIT_RATE, 1_000_000);
        format.setInteger(MediaFormat.KEY_FRAME_RATE, fps);
        // Android 10 drops surplus surface frames before encoding. PTS retains real camera time.
        format.setFloat(MediaFormat.KEY_MAX_FPS_TO_ENCODER, fps);
        format.setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, 1);
        format.setInteger(MediaFormat.KEY_PROFILE, MediaCodecInfo.CodecProfileLevel.AVCProfileBaseline);
        format.setInteger(MediaFormat.KEY_LEVEL, MediaCodecInfo.CodecProfileLevel.AVCLevel32);
        // The handset's MTK encoder accepts CBR despite omitting it from its advertised modes.
        format.setInteger(MediaFormat.KEY_BITRATE_MODE, MediaCodecInfo.EncoderCapabilities.BITRATE_MODE_CBR);
        try {
            codec = configure(encoder, format, handler);
        } catch (RuntimeException unsupportedMode) {
            format.removeKey(MediaFormat.KEY_BITRATE_MODE);
            codec = configure(encoder, format, handler);
        }
        Surface input = null;
        try {
            input = codec.createInputSurface();
            codec.start();
        } catch (RuntimeException e) {
            if (input != null) input.release();
            codec.release();
            codec = null;
            throw e;
        }
        surface = input;
    }

    private MediaCodec configure(String encoder, MediaFormat format, Handler handler) throws IOException {
        MediaCodec candidate = MediaCodec.createByCodecName(encoder);
        try {
            candidate.setCallback(callback, handler);
            candidate.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE);
            return candidate;
        } catch (RuntimeException e) {
            candidate.release();
            throw e;
        }
    }

    private final MediaCodec.Callback callback = new MediaCodec.Callback() {
        @Override public void onInputBufferAvailable(MediaCodec source, int index) { }

        @Override public void onOutputFormatChanged(MediaCodec source, MediaFormat format) {
            if (source != codec) return;
            try {
                if (format.containsKey("csd-0")) frames.config(format.getByteBuffer("csd-0"));
                if (format.containsKey("csd-1")) frames.config(format.getByteBuffer("csd-1"));
            } catch (RuntimeException e) { listener.failed(); }
        }

        @Override public void onOutputBufferAvailable(MediaCodec source, int index, MediaCodec.BufferInfo info) {
            if (source != codec) return;
            long before = frames.sequence();
            long now = SystemClock.elapsedRealtime();
            try {
                try {
                    if ((info.flags & (MediaCodec.BUFFER_FLAG_END_OF_STREAM | MediaCodec.BUFFER_FLAG_PARTIAL_FRAME)) != 0)
                        throw new IllegalStateException("Unexpected encoder output");
                    if (info.size != 0) {
                        ByteBuffer data = source.getOutputBuffer(index);
                        if (data == null || info.size < 0 || info.size > CameraBroker.MAX_VIDEO)
                            throw new IllegalStateException("Invalid encoder buffer");
                        data.position(info.offset);
                        data.limit(info.offset + info.size);
                        if ((info.flags & MediaCodec.BUFFER_FLAG_CODEC_CONFIG) != 0) frames.config(data);
                        else frames.sample(data, info.presentationTimeUs, now);
                    }
                } finally { source.releaseOutputBuffer(index, false); }
                // Some Android 10 encoders round fractional I-frame intervals to whole seconds.
                // Shorter GOPs reduce live latency and bound bursts on this handset.
                if (now >= nextSync) {
                    if (nextSync != 0) {
                        Bundle sync = new Bundle();
                        sync.putInt(MediaCodec.PARAMETER_KEY_REQUEST_SYNC_FRAME, 0);
                        source.setParameters(sync);
                    }
                    nextSync = now + 450;
                }
            } catch (RuntimeException e) { listener.failed(); return; }
            if (frames.sequence() != before) listener.published(now);
        }

        @Override public void onError(MediaCodec source, MediaCodec.CodecException error) {
            if (source == codec) listener.failed();
        }
    };

    @Override public void close() {
        MediaCodec releasing = codec;
        if (releasing == null) return;
        codec = null;
        try { releasing.release(); }
        finally { surface.release(); }
    }
}
