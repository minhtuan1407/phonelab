package net.homelab.vsmartcamera;

import android.media.Image;
import android.media.MediaCodec;
import android.media.MediaCodecInfo;
import android.media.MediaFormat;
import android.os.SystemClock;
import android.util.Log;
import java.io.ByteArrayOutputStream;
import java.io.DataOutputStream;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.util.concurrent.ScheduledThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.function.BooleanSupplier;

/** Bounded, volatile encoder. Only the authenticated disk worker can renew its lease. */
final class ArchiveEncoder {
    private static final int WIDTH = 1280, HEIGHT = 720;
    private final ScheduledThreadPoolExecutor worker = new ScheduledThreadPoolExecutor(1);
    private final AtomicBoolean queued = new AtomicBoolean();
    private final BooleanSupplier safe;
    private final ByteArrayOutputStream pending = new ByteArrayOutputStream();
    private final DataOutputStream packets = new DataOutputStream(pending);
    private final MediaCodec.BufferInfo info = new MediaCodec.BufferInfo();
    private volatile long until, videoTime;
    private volatile boolean closed;
    private MediaCodec video, audio;
    private long audioPts, retry, lastVideo;
    private byte[] config;
    private final byte[] line = new byte[WIDTH];
    private static long now() { return SystemClock.elapsedRealtime(); }

    ArchiveEncoder(BooleanSupplier safe) {
        this.safe = safe;
        worker.scheduleWithFixedDelay(() -> {
            if (!wanted(now())) { release(); return; }
            try { drain(video, false); drain(audio, true); }
            catch (RuntimeException failed) { error(failed); }
        }, 100, 100, TimeUnit.MILLISECONDS);
    }

    boolean wanted(long time) { return !closed && time < until && safe.getAsBoolean(); }
    boolean recent() {
        long last = videoTime, time = now();
        return wanted(time) && last > 0 && time - last < 3500;
    }

    synchronized CameraBroker.Reply poll() {
        if (closed || !safe.getAsBoolean()) {
            until = videoTime = 0;
            pending.reset();
            return CameraBroker.Reply.json(503, "{\"error\":\"Temperature pause\"}");
        }
        long time = now();
        if (time >= until) {
            // A manual pause stops polling. Never deliver packets left in RAM
            // from the previous lease as the start of a new recording.
            pending.reset();
            videoTime = 0;
        }
        until = time + 3500;
        byte[] body = pending.toByteArray();
        pending.reset();
        return new CameraBroker.Reply(200, body);
    }

    private synchronized void emit(int kind, long pts, byte[] data) {
        if (!wanted(now()) || data.length == 0 || data.length > 1500000) return;
        if (pending.size() + data.length + 13 > CameraBroker.MAX_VIDEO) pending.reset();
        try {
            packets.writeByte(kind);
            packets.writeLong(pts);
            packets.writeInt(data.length);
            packets.write(data);
        } catch (IOException impossible) { throw new AssertionError(impossible); }
    }

    private void openVideo() throws IOException {
        String name = CameraVideo.encoderFor(10);
        if (name == null) throw new IOException("No hardware AVC");
        video = MediaCodec.createByCodecName(name);
        MediaFormat f = MediaFormat.createVideoFormat("video/avc", WIDTH, HEIGHT);
        f.setInteger(MediaFormat.KEY_COLOR_FORMAT, MediaCodecInfo.CodecCapabilities.COLOR_FormatYUV420Flexible);
        f.setInteger(MediaFormat.KEY_BIT_RATE, 1000000);
        f.setInteger(MediaFormat.KEY_FRAME_RATE, 10);
        f.setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, 1);
        f.setInteger(MediaFormat.KEY_PROFILE, MediaCodecInfo.CodecProfileLevel.AVCProfileBaseline);
        f.setInteger(MediaFormat.KEY_LEVEL, MediaCodecInfo.CodecProfileLevel.AVCLevel32);
        video.configure(f, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE);
        video.start();
    }

    // Fit the full display-oriented preview, with even borders for 4:2:0.
    private void copy(PreviewYuv src, Image dest) {
        double ratio = Math.min(WIDTH / (double)src.width, HEIGHT / (double)src.height);
        int w = Math.max(4, (int)(src.width * ratio) & ~3);
        int h = Math.max(4, (int)(src.height * ratio) & ~3);
        Image.Plane[] planes = dest.getPlanes();
        for (int p = 0; p < 3; p++) {
            int sub = p == 0 ? 1 : 2, width = WIDTH / sub, height = HEIGHT / sub;
            int left = (width - w / sub) / 2, top = (height - h / sub) / 2;
            int base = p == 0 ? 0 : src.width * src.height + (p == 1 ? 1 : 0);
            Image.Plane plane = planes[p];
            ByteBuffer out = plane.getBuffer();
            int stride = plane.getRowStride(), step = plane.getPixelStride();
            if (p == 0 && w == WIDTH && h == HEIGHT && src.width == WIDTH && src.height == HEIGHT && stride == WIDTH && step == 1) {
                out.put(src.nv21, 0, WIDTH * HEIGHT);
                continue;
            }
            int[] cols = new int[w/sub];
            for (int x=0;x<cols.length;x++) cols[x] = (x * src.width / w) * sub;
            for (int y = 0; y < height; y++) {
                int start = y * stride;
                boolean border = y < top || y >= height - top;
                int row = base + ((y - top) * src.height / h) * src.width;
                for (int x=0;x<width;x++) {
                    byte value = border || x < left || x >= width-left ? (byte)(p==0 ? 16 : 128) : src.nv21[row + cols[x-left]];
                    if (step == 1) line[x] = value;
                    else out.put(start + x * step, value);
                }
                if (step==1) { out.position(start); out.put(line,0,width); }
            }
        }
    }

    void offer(PreviewYuv frame, long time) {
        if (!wanted(time) || !queued.compareAndSet(false,true)) return;
        worker.execute(() -> {
            try {
                if (!wanted(now()) || now()<retry || time<=lastVideo) return;
                if (video==null) openVideo();
                drain(video,false);
                int index=video.dequeueInputBuffer(20000);
                if (index<0) return;
                Image dest=video.getInputImage(index);
                if (dest==null) throw new IllegalStateException("Unavailable encoder planes");
                copy(frame,dest);
                video.queueInputBuffer(index,0,WIDTH*HEIGHT*3/2,time*1000,0);
                lastVideo=time;
                drain(video,false);
            } catch (IOException | RuntimeException failed) { error(failed); }
            finally { queued.set(false); }
        });
    }

    // If a live H.264 session already owns the camera, reuse its closed GOPs.
    void group(byte[] group,long time,int angle) {
        if (group==null || !wanted(time) || worker.getQueue().size()>8) return;
        worker.execute(() -> {
            if (!wanted(now())) return;
            if (video!=null) { video.release(); video=null; config=null; }
            ByteBuffer buf=ByteBuffer.wrap(group);
            buf.getInt();
            int last=0;
            while (buf.remaining()>=8) { int n=buf.getInt();last=buf.getInt();buf.position(buf.position()+n); }
            buf.position(4);
            boolean key=true;
            while (buf.remaining()>=8) {
                int n=buf.getInt(), offset=buf.getInt();
                byte[] data=new byte[n];buf.get(data);
                emit(key ? 4 + angle/90 : 2, time*1000 - last + offset, data);
                key=false;
            }
            videoTime=time;
        });
    }

    void sound(byte[] pcm) {
        long time=now();
        if (!recent() || worker.getQueue().size()>8) return;
        worker.execute(() -> {
            if (!recent() || now()<retry) return;
            try {
                if (audio==null) {
                    audio=MediaCodec.createEncoderByType("audio/mp4a-latm");
                    MediaFormat f=MediaFormat.createAudioFormat("audio/mp4a-latm",16000,1);
                    f.setInteger(MediaFormat.KEY_AAC_PROFILE,MediaCodecInfo.CodecProfileLevel.AACObjectLC);
                    f.setInteger(MediaFormat.KEY_BIT_RATE,64000);
                    f.setInteger(MediaFormat.KEY_MAX_INPUT_SIZE,6400);
                    audio.configure(f,null,null,MediaCodec.CONFIGURE_FLAG_ENCODE);
                    audio.start();
                }
                long start=(time-200)*1000;
                if (Math.abs(start-audioPts)>100000) audioPts=start;
                for(int pos=4;pos<pcm.length;) {
                    drain(audio,true);
                    int i=audio.dequeueInputBuffer(30000);
                    if(i<0) return;
                    ByteBuffer input=audio.getInputBuffer(i);
                    input.clear();
                    int n=Math.min(input.remaining(),pcm.length-pos)&~1;
                    if(n==0) return;
                    input.put(pcm,pos,n);
                    audio.queueInputBuffer(i,0,n,audioPts,0);
                    audioPts+=n*1000000L/32000;
                    pos+=n;
                }
                drain(audio,true);
            } catch(IOException | RuntimeException failed) { error(failed); }
        });
    }

    private void drain(MediaCodec codec,boolean sound) {
        if (codec==null) return;
        for(int count=0;count<32;count++) {
            int id=codec.dequeueOutputBuffer(info,0);
            if(id==MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) continue;
            if(id<0) return;
            try {
                if (info.size<=0 || info.size>1500000) continue;
                byte[] data=new byte[info.size];
                ByteBuffer out=codec.getOutputBuffer(id);
                out.position(info.offset);out.get(data);
                if ((info.flags & MediaCodec.BUFFER_FLAG_CODEC_CONFIG)!=0) {
                    if (!sound) config=data;
                    continue;
                }
                boolean key=(info.flags & MediaCodec.BUFFER_FLAG_KEY_FRAME)!=0;
                if (!sound && key && config!=null) emit(0,info.presentationTimeUs,config);
                emit(sound?3:key?1:2,info.presentationTimeUs,data);
                if (!sound) videoTime=now();
            } finally { codec.releaseOutputBuffer(id,false); }
        }
    }

    private void error(Exception e) {
        Log.w(MainService.TAG,"Archive encoder paused: "+e.getClass().getSimpleName()+" "+e.getMessage());
        retry=now()+5000;
        release();
    }

    private void release() {
        try { if (video!=null) video.release(); } catch(RuntimeException ignored) {}
        try { if (audio!=null) audio.release(); } catch(RuntimeException ignored) {}
        audio=video=null;config=null;audioPts=0;videoTime=0;
    }

    void shutdown() {
        closed=true;
        worker.execute(this::release);
        worker.shutdown();
    }
}
