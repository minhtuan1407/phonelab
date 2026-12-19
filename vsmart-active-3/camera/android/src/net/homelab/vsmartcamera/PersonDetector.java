package net.homelab.vsmartcamera;

import android.content.Context;
import android.content.res.AssetFileDescriptor;
import java.io.FileInputStream;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.MappedByteBuffer;
import java.nio.channels.FileChannel;
import java.util.HashMap;
import java.util.Map;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;
import org.tensorflow.lite.Interpreter;

/** One quantized local inference; retain only the current list of person boxes. */
public final class PersonDetector implements AutoCloseable {
    private static final int INPUT = 300;
    private static final float MIN_SCORE = 0.50f;
    private final Interpreter interpreter;
    private final ByteBuffer pixels = ByteBuffer.allocateDirect(INPUT * INPUT * 3).order(ByteOrder.nativeOrder());
    private final float[][][] boxes = new float[1][10][4];
    private final float[][] classes = new float[1][10];
    private final float[][] scores = new float[1][10];
    private final float[] count = new float[1];
    private final Object[] inputs = {pixels};
    private final Map<Integer, Object> outputs = new HashMap<>();

    public PersonDetector(Context context) {
        try (AssetFileDescriptor descriptor = context.getAssets().openFd("person.tflite");
             FileInputStream file = new FileInputStream(descriptor.getFileDescriptor())) {
            MappedByteBuffer model = file.getChannel().map(FileChannel.MapMode.READ_ONLY,
                    descriptor.getStartOffset(), descriptor.getDeclaredLength());
            interpreter = new Interpreter(model, new Interpreter.Options().setNumThreads(1));
        } catch (IOException e) {
            throw new IllegalStateException("Person model unavailable", e);
        }
        outputs.put(0, boxes);
        outputs.put(1, classes);
        outputs.put(2, scores);
        outputs.put(3, count);
    }

    public synchronized JSONArray detect(byte[] nv21, int width, int height, int rotationDegrees) {
        if (rotationDegrees != 0) throw new IllegalArgumentException("Expected an upright preview");
        DetectorPixels.rgb(nv21, width, height, INPUT, INPUT, pixels);
        interpreter.runForMultipleInputsOutputs(inputs, outputs);
        JSONArray result = new JSONArray();
        try {
            for (int i = 0; i < Math.min(scores[0].length, (int) count[0]); i++) {
                float score = scores[0][i];
                if (classes[0][i] != 0f || !(score >= MIN_SCORE && score <= 1)) continue;
                float[] b = boxes[0][i];
                float x = unit(b[1]), y = unit(b[0]);
                float w = unit(b[3]) - x, h = unit(b[2]) - y;
                if (!(w > 0 && h > 0)) continue;
                result.put(new JSONObject().put("x", x).put("y", y).put("w", w).put("h", h).put("score", score));
            }
        } catch (JSONException e) {
            throw new IllegalStateException("Invalid model output", e);
        }
        return result;
    }

    private static float unit(float n) { return Math.min(1f, Math.max(0f, n)); }
    public synchronized void close() { interpreter.close(); }
}
