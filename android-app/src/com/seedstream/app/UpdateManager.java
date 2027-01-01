package com.seedstream.app;

import android.app.Activity;
import android.app.AlertDialog;
import android.app.ProgressDialog;
import android.content.Intent;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;
import android.util.Log;
import android.widget.Toast;

import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.URLEncoder;
import java.security.MessageDigest;
import java.util.Locale;

/**
 * 自动更新：从远端数据集读取 version.json，有新版本则下载 APK 并调起系统安装器。
 * 更新源地址/数据集/Token 由 build.sh 生成的 UpdateConfig.java 提供（Token 不提交到仓库）。
 */
public final class UpdateManager {
    private static final String TAG = "SeedStreamUpdate";
    private static final String BASE = UpdateConfig.ENDPOINT;
    private static final String DATASET = UpdateConfig.DATASET;
    private static final String TOKEN = UpdateConfig.TOKEN;
    private static final String VERSION_PATH = UpdateConfig.VERSION_PATH;
    private static final String APK_PATH = UpdateConfig.APK_PATH;

    private UpdateManager() {}

    private static String fileUrl(String path) throws Exception {
        return BASE + "/api/v1/datasets/" + DATASET + "/repo?Source=SDK&Revision=master&FilePath="
                + URLEncoder.encode(path, "UTF-8") + "&View=False";
    }

    private static HttpURLConnection open(String url, int readTimeoutMs) throws Exception {
        HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
        c.setConnectTimeout(15000);
        c.setReadTimeout(readTimeoutMs);
        c.setInstanceFollowRedirects(true);
        c.setRequestProperty("Authorization", "Bearer " + TOKEN);
        return c;
    }

    private static int currentVersionCode(Activity act) {
        try {
            return act.getPackageManager().getPackageInfo(act.getPackageName(), 0).versionCode;
        } catch (Exception e) {
            return 0;
        }
    }

    private static String currentVersionName(Activity act) {
        try {
            return act.getPackageManager().getPackageInfo(act.getPackageName(), 0).versionName;
        } catch (Exception e) {
            return "";
        }
    }

    private static String readAll(InputStream in) throws IOException {
        ByteArrayOutputStream bos = new ByteArrayOutputStream();
        byte[] buf = new byte[8192];
        int n;
        while ((n = in.read(buf)) > 0) bos.write(buf, 0, n);
        return new String(bos.toByteArray(), "UTF-8");
    }

    private static String sha256(File f) throws Exception {
        MessageDigest md = MessageDigest.getInstance("SHA-256");
        InputStream in = new java.io.FileInputStream(f);
        byte[] buf = new byte[65536];
        int n;
        while ((n = in.read(buf)) > 0) md.update(buf, 0, n);
        in.close();
        StringBuilder sb = new StringBuilder();
        for (byte b : md.digest()) sb.append(String.format(Locale.US, "%02x", b));
        return sb.toString();
    }

    /** manual=false：静默检查，仅发现新版本时弹窗；manual=true：无更新/失败时也给提示 */
    public static void check(Activity act, boolean manual) {
        new Thread(() -> {
            if (TOKEN == null || TOKEN.isEmpty()) {
                if (manual) {
                    act.runOnUiThread(() -> Toast.makeText(act,
                            "未配置更新源（构建时未设置 SEEDSTREAM_UPDATE_TOKEN）", Toast.LENGTH_LONG).show());
                }
                return;
            }
            try {
                HttpURLConnection c = open(fileUrl(VERSION_PATH), 20000);
                int code = c.getResponseCode();
                if (code != 200) throw new IOException("服务器返回 " + code);
                String body = readAll(c.getInputStream());
                Log.i(TAG, "version.json: " + body);
                JSONObject j = new JSONObject(body);
                int remoteCode = j.optInt("versionCode", 0);
                String remoteName = j.optString("versionName", "");
                String notes = j.optString("notes", "");
                long size = j.optLong("size", 0);
                int cur = currentVersionCode(act);
                if (remoteCode > cur) {
                    act.runOnUiThread(() -> {
                        if (act.isFinishing() || act.isDestroyed()) return;
                        StringBuilder msg = new StringBuilder();
                        msg.append("当前版本 v").append(currentVersionName(act))
                                .append("，最新版本 v").append(remoteName).append("\n");
                        if (!notes.isEmpty()) msg.append("\n更新内容：\n").append(notes).append("\n");
                        if (size > 0) msg.append("\n安装包大小：").append(size / 1048576).append(" MB");
                        new AlertDialog.Builder(act)
                                .setTitle("发现新版本 v" + remoteName)
                                .setMessage(msg.toString())
                                .setPositiveButton("立即更新", (d, w) -> downloadAndInstall(act, j))
                                .setNegativeButton("稍后", null)
                                .show();
                    });
                } else if (manual) {
                    act.runOnUiThread(() -> Toast.makeText(act,
                            "当前已是最新版本（v" + currentVersionName(act) + "）", Toast.LENGTH_SHORT).show());
                }
            } catch (Exception e) {
                Log.w(TAG, "check update failed", e);
                if (manual) {
                    act.runOnUiThread(() -> Toast.makeText(act,
                            "检查更新失败：" + e.getMessage(), Toast.LENGTH_LONG).show());
                }
            }
        }, "update-check").start();
    }

    /** 已下载完成、等待用户授权后继续安装的安装包 */
    private static File pendingInstall;

    /** 从系统「安装未知应用」页面返回时调用：若已授权则继续安装 */
    public static void resumePendingInstall(Activity act) {
        File apk = pendingInstall;
        if (apk == null || !apk.exists()) return;
        if (Build.VERSION.SDK_INT >= 26 && !act.getPackageManager().canRequestPackageInstalls()) return;
        pendingInstall = null;
        installApk(act, apk);
    }

    private static void downloadAndInstall(Activity act, JSONObject info) {
        final File out = new File(act.getFilesDir(), "update.apk");
        final String expectSha = info.optString("sha256", "");
        // 已经下载过且校验通过：直接安装，不重复下载
        if (out.exists() && !expectSha.isEmpty()) {
            try {
                if (sha256(out).equalsIgnoreCase(expectSha)) {
                    installApk(act, out);
                    return;
                }
            } catch (Exception ignored) {
                // 校验失败则重新下载
            }
        }
        final ProgressDialog pd = new ProgressDialog(act);
        pd.setTitle("正在下载更新");
        pd.setMessage("请保持网络畅通…");
        pd.setProgressStyle(ProgressDialog.STYLE_HORIZONTAL);
        pd.setMax(100);
        pd.setProgress(0);
        pd.setCancelable(false);
        pd.show();

        new Thread(() -> {
            File tmp = new File(act.getFilesDir(), "update.apk.part");
            try {
                String url = info.optString("url", "");
                if (url == null || url.isEmpty()) url = fileUrl(APK_PATH);
                HttpURLConnection c = open(url, 60000);
                int code = c.getResponseCode();
                if (code != 200) throw new IOException("服务器返回 " + code);
                long total = info.optLong("size", 0);
                if (total <= 0) total = c.getContentLength();

                InputStream in = c.getInputStream();
                FileOutputStream fos = new FileOutputStream(tmp);
                byte[] buf = new byte[65536];
                long done = 0;
                int lastPct = -1;
                int n;
                while ((n = in.read(buf)) > 0) {
                    fos.write(buf, 0, n);
                    done += n;
                    if (total > 0) {
                        int pct = (int) Math.min(100, done * 100 / total);
                        if (pct != lastPct) {
                            lastPct = pct;
                            final int p = pct;
                            act.runOnUiThread(() -> pd.setProgress(p));
                        }
                    }
                }
                fos.close();
                in.close();

                String expect = info.optString("sha256", "");
                if (!expect.isEmpty()) {
                    String actual = sha256(tmp);
                    if (!actual.equalsIgnoreCase(expect)) {
                        throw new IOException("安装包校验失败（sha256 不一致）");
                    }
                }
                if (out.exists()) out.delete();
                if (!tmp.renameTo(out)) throw new IOException("无法保存安装包");
                Log.i(TAG, "update downloaded: " + out.length() + " bytes");

                act.runOnUiThread(() -> {
                    pd.dismiss();
                    installApk(act, out);
                });
            } catch (Exception e) {
                Log.w(TAG, "download failed", e);
                try { tmp.delete(); } catch (Exception ignored) {}
                act.runOnUiThread(() -> {
                    pd.dismiss();
                    Toast.makeText(act, "下载更新失败：" + e.getMessage(), Toast.LENGTH_LONG).show();
                });
            }
        }, "update-download").start();
    }

    private static void installApk(Activity act, File apk) {
        try {
            if (Build.VERSION.SDK_INT >= 26 && !act.getPackageManager().canRequestPackageInstalls()) {
                pendingInstall = apk;
                Toast.makeText(act, "请打开「允许来自此来源的应用」，返回后会自动继续安装", Toast.LENGTH_LONG).show();
                Intent i = new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:" + act.getPackageName()));
                i.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                act.startActivity(i);
                return;
            }
            pendingInstall = null;
            Uri uri = ApkProvider.uriFor(apk);
            Intent i = new Intent(Intent.ACTION_VIEW);
            i.setDataAndType(uri, "application/vnd.android.package-archive");
            i.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION | Intent.FLAG_ACTIVITY_NEW_TASK);
            act.startActivity(i);
        } catch (Exception e) {
            Log.w(TAG, "install failed", e);
            Toast.makeText(act, "无法启动安装：" + e.getMessage(), Toast.LENGTH_LONG).show();
        }
    }
}
