#include <jni.h>
#include <string.h>
#include "libseedstream.h"

JNIEXPORT jint JNICALL Java_com_seedstream_app_GoBridge_start(JNIEnv *env, jclass cls, jstring dir, jint port) {
    const char *c = (*env)->GetStringUTFChars(env, dir, NULL);
    if (c == NULL) {
        return -1;
    }
    GoString gs;
    gs.p = c;
    gs.n = (ptrdiff_t)strlen(c);
    GoInt r = StartSeedStream(gs, (GoInt)port);
    (*env)->ReleaseStringUTFChars(env, dir, c);
    return (jint)r;
}
