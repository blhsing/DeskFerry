package com.blhsing.deskferry.home;

import android.annotation.SuppressLint;
import android.media.AudioFormat;
import android.media.AudioRecord;
import android.media.MediaRecorder;
import android.util.Log;

import java.io.IOException;
import java.util.Arrays;

/**
 * Captures this device's microphone for the Work PC's remote microphone: 16-bit little-endian
 * mono PCM at {@link #RATE} Hz in {@link #CHUNK_BYTES} (20 ms) pieces, read on its own thread.
 * The caller must hold the RECORD_AUDIO permission.
 */
final class MicCapture {
    private static final String LOG_TAG = "DeskFerryScreen";
    static final int RATE = 16000;
    /** 20 ms of 16-bit mono PCM at RATE. */
    static final int CHUNK_BYTES = RATE / 50 * 2;
    /** Largest mic record the Work PC accepts (one second). */
    static final int MAX_RECORD_BYTES = RATE * 2;

    interface Sink {
        void onPcm(byte[] pcm);
    }

    interface FailureListener {
        void onFailure(String message);
    }

    private final AudioRecord record;
    private final Thread thread;
    private volatile boolean closed;

    private MicCapture(AudioRecord record, Sink sink, FailureListener failure) {
        this.record = record;
        thread = new Thread(() -> run(sink, failure), "DeskFerryScreenMic");
        thread.setDaemon(true);
    }

    /** Opens the microphone and starts sending; throws when it cannot record. */
    @SuppressLint("MissingPermission")
    static MicCapture start(Sink sink, FailureListener failure) throws IOException {
        int minimum = AudioRecord.getMinBufferSize(RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT);
        if (minimum <= 0) throw new IOException("this device cannot record 16 kHz audio");
        AudioRecord record;
        try {
            record = new AudioRecord(MediaRecorder.AudioSource.VOICE_COMMUNICATION, RATE,
                    AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT, Math.max(minimum, CHUNK_BYTES * 8));
        } catch (SecurityException ex) {
            throw new IOException("microphone permission is missing", ex);
        } catch (IllegalArgumentException ex) {
            throw new IOException("the microphone could not be opened", ex);
        }
        if (record.getState() != AudioRecord.STATE_INITIALIZED) {
            record.release();
            throw new IOException("the microphone could not be opened");
        }
        try {
            record.startRecording();
        } catch (Exception ex) {
            record.release();
            throw new IOException("the microphone could not start", ex);
        }
        if (record.getRecordingState() != AudioRecord.RECORDSTATE_RECORDING) {
            record.release();
            throw new IOException("the microphone is in use by another app");
        }
        MicCapture capture = new MicCapture(record, sink, failure);
        capture.thread.start();
        return capture;
    }

    /** Stops capture; the capture thread releases the microphone. Any thread. */
    void close() {
        closed = true;
    }

    private void run(Sink sink, FailureListener failure) {
        byte[] buffer = new byte[CHUNK_BYTES];
        try {
            while (!closed) {
                int read = record.read(buffer, 0, buffer.length);
                if (closed) break;
                if (read < 0) {
                    failure.onFailure("microphone read failed (" + read + ")");
                    break;
                }
                read -= read % 2;
                if (read > 0) sink.onPcm(Arrays.copyOf(buffer, Math.min(read, MAX_RECORD_BYTES)));
            }
        } catch (Exception ex) {
            if (!closed) failure.onFailure("microphone failed: " + ex.getMessage());
        } finally {
            try {
                record.stop();
            } catch (Exception ignored) {
            }
            record.release();
            Log.i(LOG_TAG, "screen microphone capture ended");
        }
    }
}
