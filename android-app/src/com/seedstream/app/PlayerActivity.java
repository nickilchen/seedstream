package com.seedstream.app;

import android.app.Activity;
import android.content.res.Configuration;
import android.graphics.Color;
import android.graphics.drawable.ColorDrawable;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.util.Log;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.SurfaceHolder;
import android.view.SurfaceView;
import android.view.View;
import android.view.ViewGroup;
import android.view.Window;
import android.view.WindowManager;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.SeekBar;
import android.widget.TextView;
import android.widget.Toast;

import java.util.Locale;

import tv.danmaku.ijk.media.player.IMediaPlayer;
import tv.danmaku.ijk.media.player.IjkMediaPlayer;

/**
 * 内置原生播放器：ijkplayer（FFmpeg 软解优先，失败再试硬件解码）。
 * 由 WebView 通过 AndroidBridge.playVideo(url, title) 调起，播放本地 SeedStream 流地址。
 */
public class PlayerActivity extends Activity implements SurfaceHolder.Callback {

    private static final String TAG = "SeedStreamPlayer";

    private FrameLayout root;
    private SurfaceView surfaceView;
    private LinearLayout overlay;
    private TextView titleView;
    private TextView playPauseBtn;
    private TextView curText;
    private TextView durText;
    private SeekBar seekBar;
    private TextView bufferingText;

    private IjkMediaPlayer player;
    private SurfaceHolder surfaceHolder;
    private String url = "";
    private String title = "";

    private boolean prepared = false;
    private boolean playing = false;
    private boolean seeking = false;
    private boolean softwareDecode = true; // 默认软件解码（ijkplayer 的强项），失败再试硬解
    private boolean retried = false;
    private boolean resumeOnReturn = false;
    private int durationMs = 0;
    private int lastVw = 0;
    private int lastVh = 0;
    private long lastInteraction = 0;
    private long loadStartAt = 0;

    private final Handler handler = new Handler(Looper.getMainLooper());

    private final Runnable ticker = new Runnable() {
        @Override
        public void run() {
            if (player != null && prepared && !seeking) {
                int dur = durationMs > 0 ? durationMs : (int) Math.max(0, player.getDuration());
                int pos = (int) Math.max(0, player.getCurrentPosition());
                if (dur > 0) {
                    seekBar.setProgress((int) Math.min(1000, (long) pos * 1000 / dur));
                }
                curText.setText(fmt(pos));
                if (playing && overlay.getVisibility() == View.VISIBLE
                        && System.currentTimeMillis() - lastInteraction > 4000) {
                    hideControls();
                }
            } else if (player != null && !prepared && loadStartAt > 0) {
                long sec = (System.currentTimeMillis() - loadStartAt) / 1000;
                bufferingText.setText("正在加载… 已等待 " + sec + "s（种子数据较慢时请耐心等待）");
                bufferingText.setVisibility(View.VISIBLE);
            }
            handler.postDelayed(this, 500);
        }
    };

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        getWindow().setBackgroundDrawable(new ColorDrawable(Color.BLACK));
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_FULLSCREEN);

        url = getIntent().getStringExtra("url");
        title = getIntent().getStringExtra("title");
        if (url == null) url = "";
        if (title == null) title = "";
        Log.i(TAG, "onCreate url=" + url + " title=" + title);

        buildUi();
        hideSystemBars();
    }

    private int dp(int v) {
        return (int) TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, v, getResources().getDisplayMetrics());
    }

    private void buildUi() {
        root = new FrameLayout(this);
        root.setBackgroundColor(Color.BLACK);

        surfaceView = new SurfaceView(this);
        root.addView(surfaceView, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        surfaceView.getHolder().addCallback(this);
        surfaceView.setOnClickListener(v -> toggleControls());

        overlay = new LinearLayout(this);
        overlay.setOrientation(LinearLayout.VERTICAL);
        overlay.setBackgroundColor(Color.TRANSPARENT);

        // 顶部：返回 + 标题
        LinearLayout topBar = new LinearLayout(this);
        topBar.setOrientation(LinearLayout.HORIZONTAL);
        topBar.setGravity(Gravity.CENTER_VERTICAL);
        topBar.setBackgroundColor(0x99000000);
        topBar.setPadding(dp(8), dp(6), dp(12), dp(6));

        TextView backBtn = new TextView(this);
        backBtn.setText("‹ 返回");
        backBtn.setTextColor(Color.WHITE);
        backBtn.setTextSize(TypedValue.COMPLEX_UNIT_SP, 16);
        backBtn.setPadding(dp(10), dp(8), dp(10), dp(8));
        backBtn.setOnClickListener(v -> finish());

        titleView = new TextView(this);
        titleView.setText(title);
        titleView.setTextColor(Color.WHITE);
        titleView.setTextSize(TypedValue.COMPLEX_UNIT_SP, 15);
        titleView.setSingleLine(true);
        titleView.setEllipsize(android.text.TextUtils.TruncateAt.MIDDLE);
        LinearLayout.LayoutParams titleLp = new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        titleLp.leftMargin = dp(4);
        topBar.addView(backBtn);
        topBar.addView(titleView, titleLp);

        // 中间占位（点一下切换控制条）
        View spacer = new View(this);
        spacer.setOnClickListener(v -> toggleControls());
        LinearLayout.LayoutParams spacerLp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f);

        // 底部：播放/暂停 + 时间 + 进度条 + 总时长
        LinearLayout bottomBar = new LinearLayout(this);
        bottomBar.setOrientation(LinearLayout.HORIZONTAL);
        bottomBar.setGravity(Gravity.CENTER_VERTICAL);
        bottomBar.setBackgroundColor(0x99000000);
        bottomBar.setPadding(dp(8), dp(4), dp(12), dp(4));

        playPauseBtn = new TextView(this);
        playPauseBtn.setText("暂停");
        playPauseBtn.setTextColor(Color.WHITE);
        playPauseBtn.setTextSize(TypedValue.COMPLEX_UNIT_SP, 15);
        playPauseBtn.setPadding(dp(12), dp(8), dp(12), dp(8));
        playPauseBtn.setOnClickListener(v -> togglePlayPause());

        curText = new TextView(this);
        curText.setText("00:00");
        curText.setTextColor(Color.WHITE);
        curText.setTextSize(TypedValue.COMPLEX_UNIT_SP, 12);

        seekBar = new SeekBar(this);
        seekBar.setMax(1000);
        seekBar.setProgress(0);
        LinearLayout.LayoutParams sbLp = new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        sbLp.leftMargin = dp(8);
        sbLp.rightMargin = dp(8);
        seekBar.setOnSeekBarChangeListener(new SeekBar.OnSeekBarChangeListener() {
            @Override
            public void onProgressChanged(SeekBar sb, int progress, boolean fromUser) {
                if (fromUser && durationMs > 0) {
                    curText.setText(fmt((int) ((long) durationMs * progress / 1000)));
                }
            }

            @Override
            public void onStartTrackingTouch(SeekBar sb) {
                seeking = true;
                showControls();
            }

            @Override
            public void onStopTrackingTouch(SeekBar sb) {
                seeking = false;
                if (player != null && durationMs > 0) {
                    long target = (long) durationMs * sb.getProgress() / 1000;
                    Log.i(TAG, "seekTo " + target);
                    try {
                        player.seekTo(target);
                    } catch (Exception ignored) {
                    }
                }
            }
        });

        durText = new TextView(this);
        durText.setText("00:00");
        durText.setTextColor(Color.WHITE);
        durText.setTextSize(TypedValue.COMPLEX_UNIT_SP, 12);

        bottomBar.addView(playPauseBtn);
        bottomBar.addView(curText);
        bottomBar.addView(seekBar, sbLp);
        bottomBar.addView(durText);

        overlay.addView(topBar, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        overlay.addView(spacer, spacerLp);
        overlay.addView(bottomBar, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));

        root.addView(overlay, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));

        // 加载 / 缓冲提示
        bufferingText = new TextView(this);
        bufferingText.setText("正在加载…");
        bufferingText.setTextColor(Color.WHITE);
        bufferingText.setTextSize(TypedValue.COMPLEX_UNIT_SP, 15);
        bufferingText.setBackgroundColor(0x66000000);
        bufferingText.setPadding(dp(18), dp(8), dp(18), dp(8));
        bufferingText.setVisibility(View.GONE);
        FrameLayout.LayoutParams bufLp = new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT, Gravity.CENTER);
        root.addView(bufferingText, bufLp);

        setContentView(root);
        showControls();
    }

    @Override
    public void onWindowFocusChanged(boolean hasFocus) {
        super.onWindowFocusChanged(hasFocus);
        if (hasFocus) {
            hideSystemBars();
        }
    }

    private void hideSystemBars() {
        getWindow().getDecorView().setSystemUiVisibility(
                View.SYSTEM_UI_FLAG_FULLSCREEN
                        | View.SYSTEM_UI_FLAG_HIDE_NAVIGATION
                        | View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY
                        | View.SYSTEM_UI_FLAG_LAYOUT_STABLE);
    }

    private void showControls() {
        lastInteraction = System.currentTimeMillis();
        overlay.setVisibility(View.VISIBLE);
    }

    private void hideControls() {
        overlay.setVisibility(View.GONE);
    }

    private void toggleControls() {
        if (overlay.getVisibility() == View.VISIBLE) {
            hideControls();
        } else {
            showControls();
        }
    }

    private void togglePlayPause() {
        showControls();
        if (player == null || !prepared) {
            return;
        }
        try {
            if (player.isPlaying()) {
                player.pause();
                playing = false;
                playPauseBtn.setText("播放");
            } else {
                // 播完后再点播放：从头重播
                if (durationMs > 0 && player.getCurrentPosition() >= durationMs - 800) {
                    player.seekTo(0);
                }
                player.start();
                playing = true;
                playPauseBtn.setText("暂停");
            }
        } catch (Exception ignored) {
        }
    }

    private static String fmt(int ms) {
        if (ms < 0) ms = 0;
        int totalSec = ms / 1000;
        int h = totalSec / 3600;
        int m = (totalSec % 3600) / 60;
        int s = totalSec % 60;
        if (h > 0) {
            return String.format(Locale.US, "%d:%02d:%02d", h, m, s);
        }
        return String.format(Locale.US, "%02d:%02d", m, s);
    }

    private void applyVideoSize(int w, int h) {
        if (w <= 0 || h <= 0) {
            return;
        }
        lastVw = w;
        lastVh = h;
        int rw = root.getWidth();
        int rh = root.getHeight();
        if (rw <= 0 || rh <= 0) {
            root.post(() -> applyVideoSize(lastVw, lastVh));
            return;
        }
        float scale = Math.min((float) rw / w, (float) rh / h);
        int nw = Math.max(1, (int) (w * scale));
        int nh = Math.max(1, (int) (h * scale));
        FrameLayout.LayoutParams lp = new FrameLayout.LayoutParams(nw, nh, Gravity.CENTER);
        surfaceView.setLayoutParams(lp);
    }

    @Override
    public void onConfigurationChanged(Configuration newConfig) {
        super.onConfigurationChanged(newConfig);
        hideSystemBars();
        if (lastVw > 0 && lastVh > 0) {
            root.post(() -> applyVideoSize(lastVw, lastVh));
        }
    }

    private void releasePlayer() {
        prepared = false;
        playing = false;
        if (player != null) {
            try {
                player.setOnErrorListener(null);
                player.setOnPreparedListener(null);
                player.setOnCompletionListener(null);
                player.setOnInfoListener(null);
                player.setOnVideoSizeChangedListener(null);
                player.setOnSeekCompleteListener(null);
            } catch (Exception ignored) {
            }
            try {
                player.release();
            } catch (Exception ignored) {
            }
            player = null;
        }
    }

    /** hardware=false 用 FFmpeg 软解（默认），true 用 MediaCodec 硬解 */
    private void startPlayer(boolean hw) {
        releasePlayer();
        softwareDecode = !hw;
        prepared = false;
        loadStartAt = System.currentTimeMillis();
        Log.i(TAG, "startPlayer hardware=" + hw + " retried=" + retried);

        IjkMediaPlayer p = new IjkMediaPlayer();
        player = p;
        try {
            p.setOption(IjkMediaPlayer.OPT_CATEGORY_PLAYER, "mediacodec", hw ? 1L : 0L);
            p.setOption(IjkMediaPlayer.OPT_CATEGORY_PLAYER, "mediacodec-auto-rotate", 0L);
            p.setOption(IjkMediaPlayer.OPT_CATEGORY_PLAYER, "mediacodec-handle-resolution-change", 0L);
            p.setOption(IjkMediaPlayer.OPT_CATEGORY_PLAYER, "opensles", 0L);
            p.setOption(IjkMediaPlayer.OPT_CATEGORY_PLAYER, "framedrop", 1L);
            p.setOption(IjkMediaPlayer.OPT_CATEGORY_PLAYER, "max-buffer-size", 15 * 1024 * 1024L);
            p.setOption(IjkMediaPlayer.OPT_CATEGORY_FORMAT, "analyzeduration", 1_000_000L);
            p.setOption(IjkMediaPlayer.OPT_CATEGORY_FORMAT, "user_agent", "SeedStream/1.0");
        } catch (Exception ignored) {
        }
        p.setLooping(false);

        p.setOnPreparedListener(mp -> {
            if (mp != player) return;
            prepared = true;
            loadStartAt = 0;
            durationMs = (int) Math.max(0, mp.getDuration());
            durText.setText(fmt(durationMs));
            bufferingText.setVisibility(View.GONE);
            Log.i(TAG, "onPrepared w=" + mp.getVideoWidth() + " h=" + mp.getVideoHeight() + " dur=" + durationMs + " software=" + softwareDecode);
            try {
                mp.start();
                playing = true;
            } catch (Exception e) {
                Log.w(TAG, "start failed", e);
            }
            playPauseBtn.setText("暂停");
            showControls();
            int w = mp.getVideoWidth();
            int h = mp.getVideoHeight();
            if (w > 0 && h > 0) applyVideoSize(w, h);
        });

        p.setOnVideoSizeChangedListener((mp, w, h, sarNum, sarDen) -> {
            if (mp != player) return;
            applyVideoSize(w, h);
        });

        p.setOnInfoListener((mp, what, extra) -> {
            if (mp != player) return true;
            Log.i(TAG, "onInfo what=" + what + " extra=" + extra);
            if (what == IMediaPlayer.MEDIA_INFO_BUFFERING_START) {
                if (prepared) {
                    bufferingText.setText("缓冲中…");
                    bufferingText.setVisibility(View.VISIBLE);
                }
            } else if (what == IMediaPlayer.MEDIA_INFO_BUFFERING_END
                    || what == IMediaPlayer.MEDIA_INFO_VIDEO_RENDERING_START) {
                bufferingText.setVisibility(View.GONE);
            }
            return true;
        });

        p.setOnSeekCompleteListener(mp -> {
            if (mp != player) return;
            bufferingText.setVisibility(View.GONE);
        });

        p.setOnCompletionListener(mp -> {
            if (mp != player) return;
            Log.i(TAG, "onCompletion");
            playing = false;
            playPauseBtn.setText("播放");
            seekBar.setProgress(1000);
            curText.setText(fmt(durationMs));
            showControls();
        });

        p.setOnErrorListener((mp, what, extra) -> {
            if (mp != player) return true;
            Log.e(TAG, "onError what=" + what + " extra=" + extra + " software=" + softwareDecode + " retried=" + retried);
            if (!retried) {
                retried = true;
                final boolean nextHw = softwareDecode; // 软解失败 → 试硬解；硬解失败 → 试软解
                Toast.makeText(PlayerActivity.this,
                        softwareDecode ? "软解失败，尝试硬件解码重试…" : "硬解失败，切换软件解码重试…",
                        Toast.LENGTH_SHORT).show();
                // 不要在自己的回调栈里同步释放/重建播放器，投递到主线程队列
                handler.post(() -> {
                    if (!isFinishing() && !isDestroyed()) {
                        startPlayer(nextHw);
                    }
                });
                return true;
            }
            Toast.makeText(PlayerActivity.this,
                    "播放失败（错误 " + what + "/" + extra + "）", Toast.LENGTH_LONG).show();
            finish();
            return true;
        });

        try {
            if (surfaceHolder != null) {
                p.setDisplay(surfaceHolder);
            }
            p.setDataSource(url);
            p.prepareAsync();
            bufferingText.setText("正在加载…");
            bufferingText.setVisibility(View.VISIBLE);
        } catch (Exception e) {
            Log.e(TAG, "setDataSource failed", e);
            Toast.makeText(this, "无法播放：" + e.getMessage(), Toast.LENGTH_LONG).show();
            finish();
        }
    }

    // ---------- SurfaceHolder.Callback ----------

    @Override
    public void surfaceCreated(SurfaceHolder holder) {
        surfaceHolder = holder;
        startPlayer(false); // 默认软解（FFmpeg），兼容 HEVC 10bit / MKV 等
    }

    @Override
    public void surfaceChanged(SurfaceHolder holder, int format, int width, int height) {
        surfaceHolder = holder;
    }

    @Override
    public void surfaceDestroyed(SurfaceHolder holder) {
        surfaceHolder = null;
        releasePlayer();
    }

    // ---------- 生命周期 ----------

    @Override
    protected void onResume() {
        super.onResume();
        handler.removeCallbacks(ticker);
        handler.post(ticker);
        if (resumeOnReturn && prepared && player != null) {
            try {
                player.start();
                playing = true;
                playPauseBtn.setText("暂停");
            } catch (Exception ignored) {
            }
        }
        resumeOnReturn = false;
    }

    @Override
    protected void onPause() {
        super.onPause();
        if (player != null && prepared && player.isPlaying()) {
            resumeOnReturn = true;
            try {
                player.pause();
            } catch (Exception ignored) {
            }
            playing = false;
        }
        handler.removeCallbacks(ticker);
    }

    @Override
    protected void onDestroy() {
        handler.removeCallbacks(ticker);
        releasePlayer();
        super.onDestroy();
    }
}
