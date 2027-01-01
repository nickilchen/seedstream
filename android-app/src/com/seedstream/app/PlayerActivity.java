package com.seedstream.app;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.pm.ActivityInfo;
import android.content.res.Configuration;
import android.graphics.Color;
import android.graphics.drawable.ColorDrawable;
import android.graphics.drawable.GradientDrawable;
import android.media.AudioManager;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.util.Log;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.MotionEvent;
import android.view.SurfaceHolder;
import android.view.SurfaceView;
import android.view.View;
import android.view.ViewConfiguration;
import android.view.ViewGroup;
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
 * 内置原生播放器（云盘风格交互）：ijkplayer 软解优先，失败自动切硬解。
 * 手势：单击显隐控制条 / 双击中间暂停、左右快退快进 10s /
 *       横滑拖进度 / 竖滑左侧亮度、右侧音量 / 锁定防误触。
 * 控件：倍速、画面比例（适应/铺满/16:9/4:3）、横竖屏切换；默认横屏全屏（sensorLandscape）。
 */
public class PlayerActivity extends Activity implements SurfaceHolder.Callback {

    private static final String TAG = "SeedStreamPlayer";

    private static final float[] SPEEDS = {0.5f, 0.75f, 1.0f, 1.25f, 1.5f, 2.0f};
    private static final String[] SPEED_NAMES = {"0.5x", "0.75x", "1.0x", "1.25x", "1.5x", "2.0x"};
    private static final String[] ASPECT_NAMES = {"适应", "铺满", "16:9", "4:3"};

    private FrameLayout root;
    private SurfaceView surfaceView;
    private View gestureView;
    private FrameLayout overlay;
    private TextView titleView;
    private TextView playPauseBtn;
    private TextView curText;
    private TextView durText;
    private SeekBar seekBar;
    private TextView speedBtn;
    private TextView ratioBtn;
    private TextView rotateBtn;
    private TextView lockBtn;
    private TextView unlockBtn;
    private TextView centerHint;
    private TextView sideHint;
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

    private float playbackSpeed = 1.0f;
    private int aspectMode = 0; // 0 适应 1 铺满 2 16:9 3 4:3
    private boolean locked = false;
    private boolean portraitMode = false;

    // ---- 手势状态 ----
    private int touchSlop = 0;
    private static final int MODE_NONE = 0, MODE_SEEK = 1, MODE_BRIGHT = 2, MODE_VOL = 3;
    private int touchMode = MODE_NONE;
    private float downX = 0, downY = 0;
    private int seekStartPos = 0;
    private int seekTargetPos = 0;
    private float brightStart = 0f;
    private int volStart = 0;
    private long lastTapAt = 0;
    private float lastTapX = 0, lastTapY = 0;
    private Runnable pendingTap = null;

    private AudioManager audioManager;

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
                if (playing && overlay.getVisibility() == View.VISIBLE && !locked && pendingTap == null
                        && System.currentTimeMillis() - lastInteraction > 4000) {
                    hideControls();
                }
            } else if (player != null && !prepared && loadStartAt > 0) {
                long sec = (System.currentTimeMillis() - loadStartAt) / 1000;
                bufferingText.setText("正在加载… 已等待 " + sec + "s（种子数据较慢时请耐心等待）");
                bufferingText.setVisibility(View.VISIBLE);
            }
            handler.postDelayed(this, 400);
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

        audioManager = (AudioManager) getSystemService(Context.AUDIO_SERVICE);
        touchSlop = ViewConfiguration.get(this).getScaledTouchSlop();

        buildUi();
        hideSystemBars();
    }

    private int dp(int v) {
        return (int) TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, v, getResources().getDisplayMetrics());
    }

    private GradientDrawable pill(int color, int radiusDp) {
        GradientDrawable g = new GradientDrawable();
        g.setColor(color);
        g.setCornerRadius(dp(radiusDp));
        return g;
    }

    private TextView makePillButton(String text, int textSizeSp, int hPad, int vPad) {
        TextView tv = new TextView(this);
        tv.setText(text);
        tv.setTextColor(Color.WHITE);
        tv.setTextSize(TypedValue.COMPLEX_UNIT_SP, textSizeSp);
        tv.setPadding(dp(hPad), dp(vPad), dp(hPad), dp(vPad));
        tv.setBackground(pill(0x40FFFFFF, 16));
        tv.setGravity(Gravity.CENTER);
        return tv;
    }

    private void buildUi() {
        root = new FrameLayout(this);
        root.setBackgroundColor(Color.BLACK);

        surfaceView = new SurfaceView(this);
        root.addView(surfaceView, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        surfaceView.getHolder().addCallback(this);

        // 透明手势层：接管播放区域的触摸（控制条按钮区域除外）
        gestureView = new View(this);
        gestureView.setOnTouchListener(this::onGestureTouch);
        root.addView(gestureView, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));

        // ---- 控制层（顶栏 + 底栏 + 锁定按钮） ----
        overlay = new FrameLayout(this);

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

        FrameLayout.LayoutParams topLp = new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        topLp.gravity = Gravity.TOP;
        overlay.addView(topBar, topLp);

        // 左侧中部锁定按钮（未锁定时显示在控制层里）
        lockBtn = makePillButton("锁定", 13, 12, 7);
        FrameLayout.LayoutParams lockLp = new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        lockLp.gravity = Gravity.START | Gravity.CENTER_VERTICAL;
        lockLp.leftMargin = dp(14);
        lockBtn.setOnClickListener(v -> {
            locked = true;
            hideControls();
            showUnlockButton();
        });
        overlay.addView(lockBtn, lockLp);

        // 底栏
        LinearLayout bottomBar = new LinearLayout(this);
        bottomBar.setOrientation(LinearLayout.VERTICAL);
        bottomBar.setBackgroundColor(0x99000000);
        bottomBar.setPadding(dp(10), dp(6), dp(10), dp(10));

        LinearLayout row1 = new LinearLayout(this);
        row1.setOrientation(LinearLayout.HORIZONTAL);
        row1.setGravity(Gravity.CENTER_VERTICAL);

        playPauseBtn = new TextView(this);
        playPauseBtn.setText("‖");
        playPauseBtn.setTextColor(Color.WHITE);
        playPauseBtn.setTextSize(TypedValue.COMPLEX_UNIT_SP, 18);
        playPauseBtn.setPadding(dp(12), dp(6), dp(12), dp(6));
        playPauseBtn.setOnClickListener(v -> togglePlayPause());

        curText = new TextView(this);
        curText.setText("00:00");
        curText.setTextColor(Color.WHITE);
        curText.setTextSize(TypedValue.COMPLEX_UNIT_SP, 12);
        curText.setGravity(Gravity.CENTER);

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
                if (player != null && prepared && durationMs > 0) {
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

        row1.addView(playPauseBtn);
        row1.addView(curText, new LinearLayout.LayoutParams(dp(44), ViewGroup.LayoutParams.WRAP_CONTENT));
        row1.addView(seekBar, sbLp);
        row1.addView(durText);

        LinearLayout row2 = new LinearLayout(this);
        row2.setOrientation(LinearLayout.HORIZONTAL);
        row2.setGravity(Gravity.CENTER_VERTICAL);
        row2.setPadding(0, dp(2), 0, 0);

        View spacer = new View(this);
        row2.addView(spacer, new LinearLayout.LayoutParams(0, 1, 1f));

        speedBtn = makePillButton("1.0x", 13, 12, 6);
        speedBtn.setOnClickListener(v -> showSpeedDialog());
        ratioBtn = makePillButton("适应", 13, 12, 6);
        ratioBtn.setOnClickListener(v -> cycleAspect());
        rotateBtn = makePillButton("旋转", 13, 12, 6);
        rotateBtn.setOnClickListener(v -> toggleOrientation());

        LinearLayout.LayoutParams btnLp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        btnLp.leftMargin = dp(8);
        row2.addView(speedBtn, btnLp);
        LinearLayout.LayoutParams btnLp2 = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        btnLp2.leftMargin = dp(8);
        row2.addView(ratioBtn, btnLp2);
        LinearLayout.LayoutParams btnLp3 = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        btnLp3.leftMargin = dp(8);
        row2.addView(rotateBtn, btnLp3);

        bottomBar.addView(row1, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        bottomBar.addView(row2, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));

        FrameLayout.LayoutParams bottomLp = new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        bottomLp.gravity = Gravity.BOTTOM;
        overlay.addView(bottomBar, bottomLp);

        root.addView(overlay, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));

        // ---- 中央提示（快进/快退/进度预览/比例切换） ----
        centerHint = new TextView(this);
        centerHint.setTextColor(Color.WHITE);
        centerHint.setTextSize(TypedValue.COMPLEX_UNIT_SP, 16);
        centerHint.setBackground(pill(0xAA000000, 10));
        centerHint.setPadding(dp(18), dp(10), dp(18), dp(10));
        centerHint.setVisibility(View.GONE);
        FrameLayout.LayoutParams chLp = new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT, Gravity.CENTER);
        root.addView(centerHint, chLp);

        // ---- 侧边提示（亮度/音量） ----
        sideHint = new TextView(this);
        sideHint.setTextColor(Color.WHITE);
        sideHint.setTextSize(TypedValue.COMPLEX_UNIT_SP, 15);
        sideHint.setBackground(pill(0xAA000000, 10));
        sideHint.setPadding(dp(16), dp(8), dp(16), dp(8));
        sideHint.setVisibility(View.GONE);
        FrameLayout.LayoutParams shLp = new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT,
                Gravity.CENTER_HORIZONTAL | Gravity.TOP);
        shLp.topMargin = dp(60);
        root.addView(sideHint, shLp);

        // ---- 加载 / 缓冲提示 ----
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

        // ---- 锁定后的解锁按钮（位于控制层之上） ----
        unlockBtn = makePillButton("点击解锁", 13, 14, 8);
        unlockBtn.setVisibility(View.GONE);
        FrameLayout.LayoutParams unLp = new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        unLp.gravity = Gravity.START | Gravity.CENTER_VERTICAL;
        unLp.leftMargin = dp(14);
        unlockBtn.setOnClickListener(v -> {
            locked = false;
            unlockBtn.setVisibility(View.GONE);
            handler.removeCallbacks(hideUnlockRunnable);
            showControls();
            showCenterHint("已解锁", 800);
        });
        root.addView(unlockBtn, unLp);

        setContentView(root);
        showControls();
    }

    // ---------- 提示气泡 ----------

    private final Runnable hideCenterRunnable = () -> centerHint.setVisibility(View.GONE);
    private final Runnable hideSideRunnable = () -> sideHint.setVisibility(View.GONE);
    private final Runnable hideUnlockRunnable = () -> unlockBtn.setVisibility(View.GONE);

    /** autoHideMs<=0 表示常驻，需要手动 hideCenterNow() */
    private void showCenterHint(String text, long autoHideMs) {
        centerHint.setText(text);
        centerHint.setVisibility(View.VISIBLE);
        handler.removeCallbacks(hideCenterRunnable);
        if (autoHideMs > 0) {
            handler.postDelayed(hideCenterRunnable, autoHideMs);
        }
    }

    private void hideCenterNow() {
        handler.removeCallbacks(hideCenterRunnable);
        centerHint.setVisibility(View.GONE);
    }

    private void showSideHint(String text, long autoHideMs) {
        sideHint.setText(text);
        sideHint.setVisibility(View.VISIBLE);
        handler.removeCallbacks(hideSideRunnable);
        if (autoHideMs > 0) {
            handler.postDelayed(hideSideRunnable, autoHideMs);
        }
    }

    private void showUnlockButton() {
        unlockBtn.setVisibility(View.VISIBLE);
        handler.removeCallbacks(hideUnlockRunnable);
        handler.postDelayed(hideUnlockRunnable, 2500);
    }

    // ---------- 手势处理 ----------

    private boolean onGestureTouch(View v, MotionEvent ev) {
        float x = ev.getX();
        float y = ev.getY();
        int w = v.getWidth();
        int h = v.getHeight();
        switch (ev.getActionMasked()) {
            case MotionEvent.ACTION_DOWN:
                downX = x;
                downY = y;
                touchMode = MODE_NONE;
                if (pendingTap != null) {
                    handler.removeCallbacks(pendingTap);
                    pendingTap = null;
                }
                return true;
            case MotionEvent.ACTION_MOVE: {
                if (locked) return true;
                float dx = x - downX;
                float dy = y - downY;
                if (touchMode == MODE_NONE) {
                    if (Math.abs(dx) > touchSlop || Math.abs(dy) > touchSlop) {
                        if (prepared && Math.abs(dx) > Math.abs(dy)) {
                            touchMode = MODE_SEEK;
                            seeking = true;
                            seekStartPos = (int) Math.max(0, player != null ? player.getCurrentPosition() : 0);
                            seekTargetPos = seekStartPos;
                            showControls();
                        } else if (downX < w / 2f) {
                            touchMode = MODE_BRIGHT;
                            brightStart = currentBrightness();
                        } else {
                            touchMode = MODE_VOL;
                            volStart = audioManager.getStreamVolume(AudioManager.STREAM_MUSIC);
                        }
                    }
                }
                if (touchMode == MODE_SEEK && w > 0 && durationMs > 0) {
                    int delta = (int) (dx / (float) w * durationMs);
                    seekTargetPos = Math.max(0, Math.min(durationMs, seekStartPos + delta));
                    seekBar.setProgress((int) ((long) seekTargetPos * 1000 / durationMs));
                    curText.setText(fmt(seekTargetPos));
                    String arrow = seekTargetPos >= seekStartPos ? "» " : "« ";
                    showCenterHint(arrow + fmt(seekTargetPos) + " / " + fmt(durationMs), 0);
                } else if (touchMode == MODE_BRIGHT && h > 0) {
                    float val = clampF(brightStart - dy / (float) h * 1.2f, 0.01f, 1f);
                    applyBrightness(val);
                    showSideHint("亮度 " + Math.round(val * 100) + "%", 0);
                } else if (touchMode == MODE_VOL && h > 0) {
                    int max = Math.max(1, audioManager.getStreamMaxVolume(AudioManager.STREAM_MUSIC));
                    int nv = Math.max(0, Math.min(max, Math.round(volStart - dy / (float) h * max * 1.2f)));
                    audioManager.setStreamVolume(AudioManager.STREAM_MUSIC, nv, 0);
                    showSideHint("音量 " + Math.round(nv * 100f / max) + "%", 0);
                }
                return true;
            }
            case MotionEvent.ACTION_UP:
            case MotionEvent.ACTION_CANCEL: {
                if (locked) {
                    if (ev.getActionMasked() == MotionEvent.ACTION_UP) {
                        showUnlockButton();
                    }
                    touchMode = MODE_NONE;
                    return true;
                }
                if (touchMode == MODE_SEEK) {
                    seeking = false;
                    if (ev.getActionMasked() == MotionEvent.ACTION_UP && player != null && prepared) {
                        try {
                            player.seekTo(seekTargetPos);
                        } catch (Exception ignored) {
                        }
                    }
                    hideCenterNow();
                    lastInteraction = System.currentTimeMillis();
                } else if (touchMode == MODE_BRIGHT || touchMode == MODE_VOL) {
                    handler.removeCallbacks(hideSideRunnable);
                    handler.postDelayed(hideSideRunnable, 600);
                    lastInteraction = System.currentTimeMillis();
                } else if (ev.getActionMasked() == MotionEvent.ACTION_UP) {
                    // 单击 / 双击
                    long now = System.currentTimeMillis();
                    if (now - lastTapAt < 300 && Math.abs(x - lastTapX) < dp(48) && Math.abs(y - lastTapY) < dp(48)) {
                        lastTapAt = 0;
                        onDoubleTap(x, w);
                    } else {
                        lastTapAt = now;
                        lastTapX = x;
                        lastTapY = y;
                        pendingTap = () -> {
                            pendingTap = null;
                            toggleControls();
                        };
                        handler.postDelayed(pendingTap, 260);
                    }
                }
                touchMode = MODE_NONE;
                return true;
            }
            default:
                return true;
        }
    }

    private void onDoubleTap(float x, int w) {
        if (prepared == false || player == null) {
            return;
        }
        if (x < w / 3f) {
            quickSeek(-10000, "« 快退 10 秒");
        } else if (x > w * 2 / 3f) {
            quickSeek(10000, "快进 10 秒 »");
        } else {
            togglePlayPause();
        }
    }

    private void quickSeek(int deltaMs, String hint) {
        try {
            int cur = (int) Math.max(0, player.getCurrentPosition());
            int target = cur + deltaMs;
            if (durationMs > 0) target = Math.max(0, Math.min(durationMs, target));
            else target = Math.max(0, target);
            player.seekTo(target);
            showCenterHint(hint, 700);
            if (durationMs > 0) {
                seekBar.setProgress((int) ((long) target * 1000 / durationMs));
            }
            curText.setText(fmt(target));
            lastInteraction = System.currentTimeMillis();
        } catch (Exception ignored) {
        }
    }

    private float currentBrightness() {
        float b = getWindow().getAttributes().screenBrightness;
        if (b < 0) {
            try {
                int sys = Settings.System.getInt(getContentResolver(), Settings.System.SCREEN_BRIGHTNESS, 128);
                b = sys / 255f;
            } catch (Exception e) {
                b = 0.5f;
            }
        }
        return clampF(b, 0.01f, 1f);
    }

    private void applyBrightness(float val) {
        WindowManager.LayoutParams lp = getWindow().getAttributes();
        lp.screenBrightness = val;
        getWindow().setAttributes(lp);
    }

    private static float clampF(float v, float lo, float hi) {
        return v < lo ? lo : (v > hi ? hi : v);
    }

    // ---------- 控件逻辑 ----------

    private void showSpeedDialog() {
        showControls();
        int checked = 2;
        for (int i = 0; i < SPEEDS.length; i++) {
            if (Math.abs(SPEEDS[i] - playbackSpeed) < 0.01f) {
                checked = i;
                break;
            }
        }
        new AlertDialog.Builder(this)
                .setTitle("播放速度")
                .setSingleChoiceItems(SPEED_NAMES, checked, (d, which) -> {
                    setSpeed(SPEEDS[which]);
                    d.dismiss();
                })
                .setNegativeButton("取消", null)
                .show();
    }

    private void setSpeed(float s) {
        playbackSpeed = s;
        for (int i = 0; i < SPEEDS.length; i++) {
            if (Math.abs(SPEEDS[i] - s) < 0.01f) {
                speedBtn.setText(SPEED_NAMES[i]);
                break;
            }
        }
        try {
            if (player != null && prepared) {
                player.setSpeed(s);
            }
        } catch (Exception e) {
            Log.w(TAG, "setSpeed failed", e);
        }
        showCenterHint("倍速 " + speedBtn.getText(), 800);
    }

    private void cycleAspect() {
        aspectMode = (aspectMode + 1) % ASPECT_NAMES.length;
        ratioBtn.setText(ASPECT_NAMES[aspectMode]);
        showCenterHint("画面比例：" + ASPECT_NAMES[aspectMode], 900);
        if (lastVw > 0 && lastVh > 0) {
            applyVideoSize(lastVw, lastVh);
        }
        lastInteraction = System.currentTimeMillis();
    }

    private void toggleOrientation() {
        portraitMode = !portraitMode;
        setRequestedOrientation(portraitMode
                ? ActivityInfo.SCREEN_ORIENTATION_SENSOR_PORTRAIT
                : ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE);
        showCenterHint(portraitMode ? "竖屏" : "横屏全屏", 800);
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
                playPauseBtn.setText("▶");
            } else {
                // 播完后再点播放：从头重播
                if (durationMs > 0 && player.getCurrentPosition() >= durationMs - 800) {
                    player.seekTo(0);
                }
                player.start();
                playing = true;
                playPauseBtn.setText("‖");
            }
        } catch (Exception ignored) {
        }
        lastInteraction = System.currentTimeMillis();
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
        float vw = w, vh = h;
        if (aspectMode == 2) {
            vw = 16;
            vh = 9;
        } else if (aspectMode == 3) {
            vw = 4;
            vh = 3;
        }
        float scale;
        if (aspectMode == 1) {
            scale = Math.max(rw / vw, rh / vh); // 铺满：裁切
        } else {
            scale = Math.min(rw / vw, rh / vh); // 适应屏幕
        }
        int nw = Math.max(1, Math.round(vw * scale));
        int nh = Math.max(1, Math.round(vh * scale));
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
            p.setOption(IjkMediaPlayer.OPT_CATEGORY_PLAYER, "soundtouch", 1L);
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
                if (playbackSpeed != 1.0f && mp instanceof IjkMediaPlayer) {
                    ((IjkMediaPlayer) mp).setSpeed(playbackSpeed);
                }
            } catch (Exception ignored) {
            }
            try {
                mp.start();
                playing = true;
            } catch (Exception e) {
                Log.w(TAG, "start failed", e);
            }
            playPauseBtn.setText("‖");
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
            playPauseBtn.setText("▶");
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
                playPauseBtn.setText("‖");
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
            playPauseBtn.setText("▶");
        }
        handler.removeCallbacks(ticker);
    }

    @Override
    protected void onDestroy() {
        handler.removeCallbacks(ticker);
        if (pendingTap != null) {
            handler.removeCallbacks(pendingTap);
            pendingTap = null;
        }
        handler.removeCallbacks(hideCenterRunnable);
        handler.removeCallbacks(hideSideRunnable);
        handler.removeCallbacks(hideUnlockRunnable);
        releasePlayer();
        super.onDestroy();
    }
}
