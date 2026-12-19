package net.homelab.vsmartcamera;

import java.util.concurrent.Semaphore;

/** A timed-out Camera2 open has no handle to close until Android eventually calls back. */
final class OpenDelivery<T> {
    private final Semaphore slots;
    private final long began;
    private volatile T target;
    private boolean pending = true;

    private OpenDelivery(T target, Semaphore slots, long began) {
        this.target = target;
        this.slots = slots;
        this.began = began;
    }

    static <T> OpenDelivery<T> reserve(T target, Semaphore slots, long now) {
        return slots.tryAcquire() ? new OpenDelivery<>(target, slots, now) : null;
    }

    T target() { return target; }
    void detach() { target = null; }

    synchronized T arrived() {
        if (pending) {
            pending = false;
            slots.release();
        }
        return target;
    }

    synchronized boolean retireIfSilent(long now) {
        if (!pending || target == null || now - began < 7000) return false;
        // The late callback keeps only this small object. It can never start a stream.
        detach();
        return true;
    }
}
