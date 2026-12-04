package com.enterpriseim.client;

import android.util.Log;
import java.io.IOException;
import java.io.OutputStream;

/** One owned destination; payload is private until the final copy. */
public final class ExportSession {
    public interface OpenOutput { OutputStream open() throws Exception; }
    public interface DeleteDocument { boolean delete() throws Exception; }
    /** Failure at a classified stage; stage and attempt count stay machine-readable. */
    public static final class StageFailure extends IOException {
        public final String stage;
        public final int attempts;
        StageFailure(String stage, int attempts, Exception cause) {
            super(cause == null ? "Export stage failed" : "Export stage failed: " + cause, cause);
            this.stage = stage; this.attempts = attempts;
        }
    }
    private static final int MAX_FINISH_ATTEMPTS = 3;
    private static final long RETRY_DELAY_MS = 500L;
    private static void logAttempt(String stage, int attempt, int max, Exception error) {
        Log.w("EnterpriseIM", "export_fail stage=" + stage + " attempt=" + attempt + "/" + max
            + " error=" + error.getClass().getSimpleName() + " message=" + error.getMessage());
    }
    private static final class Buffer {
        // Fixed blocks avoid a second full payload allocation when the buffer grows.
        private final byte[][] blocks = new byte[800][];
        private int size;
        int size() { return size; }
        void write(byte[] bytes) {
            int offset = 0;
            while (offset < bytes.length) {
                int index = size / 32768, used = size % 32768;
                if (blocks[index] == null) blocks[index] = new byte[32768];
                int count = Math.min(bytes.length - offset, 32768 - used);
                System.arraycopy(bytes, offset, blocks[index], used, count);
                offset += count; size += count;
            }
        }
        void writeTo(OutputStream stream) throws IOException {
            for (int index = 0, remaining = size; remaining > 0; index++) {
                int count = Math.min(remaining, 32768);
                stream.write(blocks[index], 0, count); remaining -= count;
            }
        }
        void erase() {
            for (int index = 0; index < blocks.length; index++) {
                if (blocks[index] != null) {
                    java.util.Arrays.fill(blocks[index], (byte) 0);
                    blocks[index] = null;
                }
            }
            size = 0;
        }
    }
    private final Buffer buffer = new Buffer();
    private final OpenOutput output;
    private final DeleteDocument delete;
    private boolean terminal;
    public ExportSession(OpenOutput output, DeleteDocument delete) { this.output = output; this.delete = delete; }
    public void write(byte[] bytes) throws IOException {
        if (terminal || bytes.length > 32768 || (long)buffer.size() + bytes.length > 26214400L) throw new IOException("Invalid export write");
        buffer.write(bytes);
    }
    public void finish() throws Exception {
        if (terminal || buffer.size() == 0) throw new IOException("Invalid export finish");
        terminal = true;
        // The final copy is the only provider IPC of a finished transfer; the
        // destination is a freshly allocated document and the buffer replays
        // identically, so a failed attempt is retried against the same document.
        StageFailure last = null;
        try {
            for (int attempt = 1; attempt <= MAX_FINISH_ATTEMPTS; attempt++) {
                try {
                    finishOnce();
                    return;
                } catch (StageFailure failure) {
                    last = failure;
                    logAttempt(failure.stage, attempt, MAX_FINISH_ATTEMPTS, failure);
                    if (attempt < MAX_FINISH_ATTEMPTS) sleepUntilRetry(attempt);
                }
            }
            throw new StageFailure(last.stage, MAX_FINISH_ATTEMPTS, last);
        } finally { buffer.erase(); }
    }
    private void finishOnce() throws Exception {
        String stage = "finish.open";
        try {
            OutputStream stream = output.open();
            if (stream == null) throw new IOException("Cannot open export destination");
            try {
                stage = "finish.write";
                buffer.writeTo(stream);
                stage = "finish.flush";
                stream.flush();
            } finally {
                stage = "finish.close";
                try { stream.close(); }
                catch (Exception error) { throw new StageFailure(stage, 1, error); }
            }
        } catch (Exception error) {
            if (error instanceof StageFailure) throw error;
            throw new StageFailure(stage, 1, error);
        }
    }
    private static void sleepUntilRetry(int attempt) throws StageFailure {
        try { Thread.sleep(RETRY_DELAY_MS); }
        catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
            throw new StageFailure("finish.retry", attempt, interrupted);
        }
    }
    public void abort() throws Exception {
        terminal = true;
        buffer.erase();
        try {
            if (!delete.delete()) throw new IOException("Export destination cleanup failed");
        } catch (Exception error) {
            logAttempt("abort.delete", 1, 1, error);
            throw error;
        }
    }
}
