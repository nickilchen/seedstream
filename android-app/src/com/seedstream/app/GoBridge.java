package com.seedstream.app;

/** 启动内嵌的 SeedStream Go 服务（libseedstream.so，监听 127.0.0.1:port） */
public final class GoBridge {
    static {
        System.loadLibrary("seedstream");
        System.loadLibrary("seedstreamjni");
    }

    private GoBridge() {}

    /** 返回 0 表示成功，非 0 为 Go 侧错误码 */
    public static native int start(String dataDir, int port);
}
