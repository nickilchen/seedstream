const getLanguage = (code) => {
  const lang = new Intl.DisplayNames(["zh-CN"], { type: "language" });
  return lang.of(code);
};

let settings = {
  enableProxy: false,
  proxyUrl: "",
  enableProwlarr: false,
  prowlarrHost: "",
  prowlarrApiKey: "",
  enableJackett: false,
  jackettHost: "",
  jackettApiKey: "",
};

const searchWrapper = document.querySelector("#search-wrapper");
var player = null;

function doubleTapFF(options) {
	var videoElement = this
	var videoElementId = this.id();
	document.getElementById(videoElementId).addEventListener("touchstart", tapHandler);
	var tapedTwice = false;
	function tapHandler(e) {
		if (!videoElement.paused()) {

			if (!tapedTwice) {
				tapedTwice = true;
				setTimeout(function () {
					tapedTwice = false;
				}, 300);
				return false;
			}
			e.preventDefault();
			var br = document.getElementById(videoElementId).getBoundingClientRect();


			var x = e.touches[0].clientX - br.left;
			var y = e.touches[0].clientY - br.top;

			if (x <= br.width / 2) {
				videoElement.currentTime(player.currentTime() - 10)
			} else {
				videoElement.currentTime(player.currentTime() + 10)

			}
		}


	}
}
videojs.registerPlugin('doubleTapFF', doubleTapFF);

(async function ($) {
  // toggle dark mode button
  const toggleDarkMode = () => {
    const html = document.querySelector("html");
    html.classList.toggle("dark");
    localStorage.setItem(
      "theme",
      html.classList.contains("dark") ? "dark" : "light"
    );
  };
  const toggleDarkModeButton = document.querySelector("#toggle_theme");
  toggleDarkModeButton.addEventListener("click", toggleDarkMode);

  // handle past button
  const pastButton = document.querySelector("#copy_magnet");
  pastButton.addEventListener("click", async () => {
    navigator.clipboard.readText().then((text) => {
      document.getElementById("magnet").value = text;
    });
  });

  // handle demo button
  const demoButton = document.querySelector("#demo_torrent");
  demoButton.addEventListener("click", async () => {
    document.getElementById("magnet").value =
      "magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10&dn=Sintel&tr=udp%3A%2F%2Fexplodie.org%3A6969&tr=udp%3A%2F%2Ftracker.coppersurfer.tk%3A6969&tr=udp%3A%2F%2Ftracker.empire-js.us%3A1337&tr=udp%3A%2F%2Ftracker.leechers-paradise.org%3A6969&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337&tr=wss%3A%2F%2Ftracker.btorrent.xyz&tr=wss%3A%2F%2Ftracker.fastcast.nz&tr=wss%3A%2F%2Ftracker.openwebtorrent.com&ws=https%3A%2F%2Fwebtorrent.io%2Ftorrents%2F&xs=https%3A%2F%2Fwebtorrent.io%2Ftorrents%2Fsintel.torrent";

    startPlayback();
  });

  const form = document.querySelector("#torrent-form");
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    startPlayback();
  });

  // Playback compatibility: the server probes and remuxes, the browser
  // decides direct vs remux vs unsupported since only it knows its codecs
  const MIME_BY_EXT = {
    mp4: "video/mp4",
    m4v: "video/mp4",
    webm: "video/webm",
    mkv: "video/x-matroska",
    avi: "video/x-msvideo",
  };
  const guessMime = (name) =>
    MIME_BY_EXT[name.split(".").pop().toLowerCase()] || "video/mp4";

  let capabilitiesCache = null;
  const getCapabilities = async () => {
    if (!capabilitiesCache) {
      capabilitiesCache = await fetch("/api/v1/capabilities")
        .then((r) => r.json())
        .catch(() => ({ ffmpeg: false }));
    }
    return capabilitiesCache;
  };

  // codecs missing here are treated as undecodable
  const CODEC_TYPES = {
    h264: 'video/mp4; codecs="avc1.640029"',
    hevc: 'video/mp4; codecs="hvc1.1.6.L123.B0"',
    av1: 'video/mp4; codecs="av01.0.08M.08"',
    vp8: 'video/webm; codecs="vp8"',
    vp9: 'video/webm; codecs="vp09.00.40.08"',
    aac: 'audio/mp4; codecs="mp4a.40.2"',
    mp3: "audio/mpeg",
    flac: 'audio/mp4; codecs="flac"',
    opus: 'audio/webm; codecs="opus"',
    vorbis: 'audio/webm; codecs="vorbis"',
    ac3: 'audio/mp4; codecs="ac-3"',
    eac3: 'audio/mp4; codecs="ec-3"',
  };
  const codecProbeEl = document.createElement("video");
  const canDecode = (codec) => {
    const type = CODEC_TYPES[codec];
    return type ? codecProbeEl.canPlayType(type) !== "" : false;
  };

  const pickSource = async (sessionId, file) => {
    const directUrl = "/api/v1/torrent/" + sessionId + "/stream/" + file.index;
    const ext = file.name.split(".").pop().toLowerCase();
    const fallback = {
      mode: "direct",
      src: directUrl,
      type: guessMime(file.name),
      directUrl,
      probe: null,
    };

    const caps = await getCapabilities();
    if (!caps.ffmpeg) {
      return fallback;
    }

    let probe = null;
    const probeCtrl = new AbortController();
    const probeTimer = setTimeout(() => probeCtrl.abort(), 35000);
    try {
      const res = await fetch(
        `/api/v1/torrent/${sessionId}/probe/${file.index}`,
        { signal: probeCtrl.signal }
      ).catch(() => null);
      if (res && res.ok) {
        probe = await res.json();
      }
    } catch (_) {
    } finally {
      clearTimeout(probeTimer);
    }
    if (!probe) {
      return { ...fallback, probeTimedOut: true };
    }

    const video = probe.streams.find((s) => s.type === "video");
    const audios = probe.streams.filter((s) => s.type === "audio");
    const defaultAudio = audios.find((a) => a.default) || audios[0];
    if (!video) {
      return fallback;
    }

    const videoOk = canDecode(video.codec);
    const audioOk = !defaultAudio || canDecode(defaultAudio.codec);
    const nativeContainer = ext === "mp4" || ext === "m4v" || ext === "webm";

    if (!videoOk) {
      return { mode: "unsupported", probe, video, directUrl };
    }
    if (nativeContainer && audioOk) {
      return { ...fallback, probe };
    }

    const remuxUrl = (opts = {}) => {
      const params = new URLSearchParams();
      if (opts.audio != null) params.set("audio", opts.audio);
      if (opts.t) params.set("t", opts.t.toFixed(3));
      const qs = params.toString();
      return (
        "/api/v1/torrent/" +
        sessionId +
        "/remux/" +
        file.index +
        (qs ? "?" + qs : "")
      );
    };
    const currentAudio = defaultAudio ? defaultAudio.index : null;
    return {
      mode: "remux",
      src: remuxUrl({ audio: currentAudio }),
      type: "video/mp4",
      probe,
      video,
      audios,
      remuxUrl,
      directUrl,
      currentAudio,
      audioWarning: !audioOk,
      audioCodec: defaultAudio ? defaultAudio.codec : null,
    };
  };

  const removeExternalPanel = () => {
    const panel = document.querySelector("#external-player-panel");
    if (panel) {
      panel.remove();
    }
  };

  const showExternalPanel = (chosen) => {
    removeExternalPanel();
    const absUrl = new URL(chosen.directUrl, location.href).href;

    const panel = document.createElement("div");
    panel.id = "external-player-panel";
    panel.className = "w-full mt-6 border rounded-lg p-4 flex flex-col gap-3";

    const msg = document.createElement("p");
    msg.className = "text-sm text-muted-foreground";
    const codec = chosen.video ? chosen.video.codec.toUpperCase() : "an unknown codec";
    msg.textContent =
      `这个视频的编码是 ${codec}` +
      `${chosen.video && chosen.video.profile ? "（" + chosen.video.profile + "）" : ""}` +
      " ，当前浏览器无法解码。请用 VLC 或 mpv 等外部播放器播放。";

    const row = document.createElement("div");
    row.className = "flex flex-wrap gap-2";

    const copyBtn = document.createElement("button");
    copyBtn.type = "button";
    copyBtn.className = "btn small";
    copyBtn.textContent = "复制流地址";
    copyBtn.addEventListener("click", () => {
      navigator.clipboard.writeText(absUrl).then(() => {
        butterup.toast({
          message: "流地址已复制，在 VLC 中：媒体 → 打开网络串流",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "success",
        });
      });
    });

    const vlcLink = document.createElement("a");
    vlcLink.className = "btn small";
    vlcLink.textContent = "用 VLC 打开";
    vlcLink.href = "vlc://" + absUrl;

    row.append(copyBtn, vlcLink);
    panel.append(msg, row);
    document.querySelector("main").appendChild(panel);
    panel.scrollIntoView({ behavior: "smooth" });
  };

  // Remux streams can't byte-range seek; out-of-buffer seeks restart
  // ffmpeg at the target time
  const attachRemuxPlayback = (chosen) => {
    if (!player.__origCurrentTime) {
      player.__origCurrentTime = player.currentTime.bind(player);
      player.__origDuration = player.duration.bind(player);
    }
    let offset = 0;
    let seekTimer = null;
    const total = (chosen.probe && chosen.probe.duration) || 0;

    const reload = (t) => {
      offset = t || 0;
      player.src({
        src: chosen.remuxUrl({
          audio: chosen.currentAudio,
          t: offset || undefined,
        }),
        type: "video/mp4",
      });
      player.one("loadedmetadata", () => player.trigger("durationchange"));
      player.play();
    };
    chosen.reload = reload;
    chosen.getAbsoluteTime = () => offset + (player.__origCurrentTime() || 0);

    player.duration = () => total || player.__origDuration();
    player.currentTime = (t) => {
      if (t === undefined) {
        return offset + (player.__origCurrentTime() || 0);
      }
      const target = Math.max(0, total ? Math.min(t, total - 0.5) : t);
      const local = target - offset;
      const buffered = player.buffered();
      const bufferedEnd =
        buffered && buffered.length ? buffered.end(buffered.length - 1) : 0;
      if (local >= 0 && local <= bufferedEnd) {
        player.__origCurrentTime(local);
      } else {
        clearTimeout(seekTimer);
        seekTimer = setTimeout(() => reload(target), 400);
      }
      return player;
    };
  };

  const buildAudioSelect = (chosen) => {
    const select = document.createElement("select");
    select.id = "audio-select";
    select.className = "video-select audio-select";
    select.setAttribute("aria-label", "选择音轨");
    chosen.audios.forEach((a) => {
      const option = document.createElement("option");
      option.value = String(a.index);
      const lang =
        a.language && a.language !== "und" ? getLanguage(a.language) : null;
      const name = a.title || lang || `Track ${a.index}`;
      const detail = a.codec + (a.channels ? ` ${a.channels}ch` : "");
      option.textContent = `${name} (${detail})`;
      select.appendChild(option);
    });
    select.value = String(chosen.currentAudio);
    select.addEventListener("change", () => {
      const resumeAt = chosen.getAbsoluteTime ? chosen.getAbsoluteTime() : 0;
      chosen.currentAudio = parseInt(select.value, 10);
      if (chosen.reload) {
        chosen.reload(resumeAt);
      }
    });
    document.querySelector("#video-player").appendChild(select);
  };

  const setupChosenPlayback = (chosen) => {
    const oldAudioSelect = document.querySelector("#audio-select");
    if (oldAudioSelect) {
      oldAudioSelect.remove();
    }
    removeExternalPanel();

    if (chosen.mode === "remux") {
      attachRemuxPlayback(chosen);
      if (chosen.audios && chosen.audios.length > 1) {
        buildAudioSelect(chosen);
      }
      if (chosen.audioWarning) {
        butterup.toast({
          message: `The ${(chosen.audioCodec || "").toUpperCase()} audio track can't be decoded by this browser, so the video may play silently. Use an external player for sound.`,
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "info",
        });
      }
    } else if (player.__origCurrentTime) {
      // back on a direct source, restore the original methods
      delete player.currentTime;
      delete player.duration;
    }
  };

  // Never dispatch synthetic submit events at this form: they're
  // non-cancelable, so Firefox runs a real submission and reloads the page
  let playbackSeq = 0;
  let currentSessionId = null;
  let currentFiles = [];
  let currentOrderedVideos = [];
  let currentSuspectSet = new Set();

  const VIDEO_FILE_RE = /\.(mp4|m4v|mkv|webm|avi|mov|ts|m2ts|mts|mpg|mpeg|flv|wmv|ogv)$/i;
  const SUB_FILE_RE = /\.(srt|vtt|sub)$/i;

  const isSuspectVideo = (file, maxSize) =>
    file.size < Math.max(50 * 1024 * 1024, maxSize * 0.05) ||
    /(^|[\s._-])(sample|trailer)([\s._-]|$)/i.test(file.name);

  const naturalCompare = (a, b) =>
    a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" });

  const buildSubtitleTracksFor = (videoFile, multi) => {
    const path = videoFile.name;
    const dir = path.includes("/") ? path.slice(0, path.lastIndexOf("/")) : "";
    const vBase = path.split("/").pop().replace(/\.[^.]+$/, "").toLowerCase();
    const epOf = (s) => {
      const m = s.match(/s\d{1,2}[\s._-]*e\d{1,3}/i) || s.match(/第\s*\d+\s*[集话]/);
      return m ? m[0].toLowerCase().replace(/[\s._-]/g, "") : "";
    };
    const vEp = epOf(vBase);

    const subs = currentFiles.filter((f) => SUB_FILE_RE.test(f.name));
    const matched = subs.filter((s) => {
      if (!multi) return true; // single video: keep all subtitle tracks available
      const sp = s.name;
      const sdir = sp.includes("/") ? sp.slice(0, sp.lastIndexOf("/")) : "";
      const sBase = sp.split("/").pop().replace(/\.[^.]+$/, "").toLowerCase();
      if (vEp) return epOf(sBase) === vEp;
      if (dir && sdir !== dir && !sBase.startsWith(vBase)) return false;
      return (
        sBase === vBase ||
        sBase.startsWith(vBase + ".") ||
        sBase.startsWith(vBase + " ") ||
        sBase.startsWith(vBase + "_") ||
        sBase.startsWith(vBase + "-")
      );
    });

    return matched.map((subFile) => {
      let language = "en";
      let langName = "英语";
      const langMatch = subFile.name.match(/\.([a-z]{2,3})\.(srt|vtt|sub)$/i);
      if (langMatch) {
        language = langMatch[1];
        try { langName = getLanguage(language); } catch (_) { langName = language.toUpperCase(); }
      }
      const shortName = subFile.name.split("/").pop().replace(/\.[^.]+$/, "");
      return {
        src: "/api/v1/torrent/" + currentSessionId + "/stream/" + subFile.index + ".vtt?format=vtt",
        srclang: language,
        label: matched.length > 1 && shortName.toLowerCase() !== vBase ? shortName : langName,
        kind: "subtitles",
        type: "vtt",
      };
    });
  };

  const ensurePlayerStage = () => {
    let stage = document.querySelector("#player-stage");
    if (!stage) {
      const initial = document.querySelector("#video-player");
      stage = document.createElement("div");
      stage.id = "player-stage";
      stage.style.width = "100%";
      stage.style.marginTop = "1.5rem";
      initial.parentNode.insertBefore(stage, initial);
      initial.remove();
    }
    return stage;
  };

  const resetPlayButtons = () => {
    const btn = form.querySelector("button[type=submit]");
    btn.removeAttribute("disabled");
    btn.innerHTML = "立即播放";
    btn.classList.remove("loader");
    document.querySelectorAll(".play-torrent").forEach((el) => {
      el.removeAttribute("disabled");
      el.innerHTML = "观看";
      el.classList.remove("loader");
    });
  };

  const renderVideoPicker = (stage, activeFileIndex, statusText) => {
    if (currentOrderedVideos.length <= 1) return;
    const bar = document.createElement("div");
    bar.id = "video-file-bar";

    const info = document.createElement("div");
    info.className = "bp-filebar-info";
    info.innerHTML = "<span></span> <span class=\"bp-filebar-stats\"></span>";
    info.firstChild.textContent = "\u5171 " + currentOrderedVideos.length + " \u4e2a\u89c6\u9891\u6587\u4ef6" + (statusText ? " \u00b7 " + statusText : "") + " \u00b7 ";

    const controls = document.createElement("div");
    controls.className = "bp-filebar-controls";

    const prevBtn = document.createElement("button");
    prevBtn.type = "button";
    prevBtn.className = "bp-filebar-btn";
    prevBtn.textContent = "\u4e0a\u4e00\u96c6";

    const select = document.createElement("select");
    select.setAttribute("id", "video-select");
    select.setAttribute("aria-label", "选择视频文件");

    const suspects = currentOrderedVideos.filter((f) => currentSuspectSet.has(f.index));
    const mainOnes = currentOrderedVideos.filter((f) => !currentSuspectSet.has(f.index));

    const makeOption = (file) => {
      const opt = document.createElement("option");
      opt.value = String(file.index);
      opt.textContent = file.name + "  (" + formatBytes(file.size) + ")";
      return opt;
    };

    if (suspects.length && mainOnes.length) {
      const g1 = document.createElement("optgroup");
      g1.label = "\u6b63\u7247 / \u5019\u9009";
      mainOnes.forEach((f) => g1.appendChild(makeOption(f)));
      select.appendChild(g1);
      const g2 = document.createElement("optgroup");
      g2.label = "\u5c0f\u6587\u4ef6\uff08\u53ef\u80fd\u662f\u5e7f\u544a / \u9884\u544a\u7247\uff09";
      suspects.forEach((f) => g2.appendChild(makeOption(f)));
      select.appendChild(g2);
    } else {
      currentOrderedVideos.forEach((f) => select.appendChild(makeOption(f)));
    }
    select.value = String(activeFileIndex);

    const nextBtn = document.createElement("button");
    nextBtn.type = "button";
    nextBtn.className = "bp-filebar-btn";
    nextBtn.textContent = "\u4e0b\u4e00\u96c6";

    const idxInOrder = () => currentOrderedVideos.findIndex((f) => f.index === parseInt(select.value, 10));
    prevBtn.disabled = currentOrderedVideos.findIndex((f) => f.index === activeFileIndex) <= 0;
    nextBtn.disabled =
      currentOrderedVideos.findIndex((f) => f.index === activeFileIndex) === currentOrderedVideos.length - 1;

    prevBtn.addEventListener("click", () => {
      const i = currentOrderedVideos.findIndex((f) => f.index === parseInt(select.value, 10));
      if (i > 0) playVideoFile(currentOrderedVideos[i - 1].index);
    });
    nextBtn.addEventListener("click", () => {
      const i = currentOrderedVideos.findIndex((f) => f.index === parseInt(select.value, 10));
      if (i >= 0 && i < currentOrderedVideos.length - 1) playVideoFile(currentOrderedVideos[i + 1].index);
    });
    select.addEventListener("change", () => {
      const f = currentOrderedVideos.find((f) => f.index === parseInt(select.value, 10));
      if (f) playVideoFile(f.index);
    });

    if (window.AndroidBridge && typeof window.AndroidBridge.openExternalPlayer === "function") {
      const extBtn = document.createElement("button");
      extBtn.type = "button";
      extBtn.className = "bp-filebar-btn";
      extBtn.textContent = "外部播放器";
      extBtn.addEventListener("click", () => {
        const f = currentOrderedVideos.find((x) => x.index === parseInt(select.value, 10));
        if (!f) return;
        window.AndroidBridge.openExternalPlayer(location.origin + "/api/v1/torrent/" + currentSessionId + "/stream/" + f.index);
      });
      controls.append(prevBtn, select, nextBtn, extBtn);
    } else {
      controls.append(prevBtn, select, nextBtn);
    }
    bar.append(info, controls);
    stage.insertBefore(bar, stage.firstChild);
  };

  const pollSessionStats = (statusEl) => {
    const timer = setInterval(async () => {
      if (!statusEl || !statusEl.isConnected || !currentSessionId) {
        clearInterval(timer);
        return;
      }
      try {
        const res = await fetch("/api/v1/sessions");
        if (!res.ok) return;
        const list = await res.json();
        const s = list.find((x) => x.id === currentSessionId);
        if (s) {
          statusEl.textContent =
            "\u7d2f\u8ba1\u5df2\u4e0b " + formatBytes(s.complete) + " \u00b7 peers " + s.peers;
        }
      } catch (_) {}
    }, 3000);
  };

  const CODEC_LABELS = {
    hevc: "HEVC (H.265)", h264: "H.264 / AVC", av1: "AV1", vp9: "VP9", vp8: "VP8",
    mpeg4: "MPEG-4 Part 2", msmpeg4v3: "DivX/XviD", vc1: "VC-1", wmv3: "WMV3", mpeg2video: "MPEG-2"
  };

  const renderCodecPanel = (stage, chosen, file, opts = {}) => {
    const old = document.querySelector("#codec-panel");
    if (old) old.remove();
    const v = chosen.video || (chosen.probe && chosen.probe.streams && chosen.probe.streams.find((s) => s.type === "video")) || null;
    const codecName = v ? (CODEC_LABELS[v.codec] || v.codec.toUpperCase()) + (v.profile ? " " + v.profile : "") : "当前编码";
    const absUrl = new URL(chosen.directUrl, location.href).href;

    const panel = document.createElement("div");
    panel.id = "codec-panel";
    panel.className = "bp-codec-panel";

    const title = document.createElement("p");
    title.className = "bp-codec-title";
    title.textContent = opts.timeoutNote
      ? "编码探测超时，已直接尝试播放（若黑屏/报错可用下方方式外放）"
      : opts.playError
      ? codecName + " 播放失败：浏览器无法解码这个编码（文件本身没有损坏）"
      : "浏览器不支持 " + codecName + " 解码（不是文件损坏）";

    const desc = document.createElement("p");
    desc.className = "bp-codec-desc";
    desc.textContent = "文件 " + file.name.split("/").pop() + " 已加载。用 VLC 或 mpv 打开下面的流地址即可边下边播，原生支持 H.265 10bit。上下集切换随时可用。";

    const urlInput = document.createElement("input");
    urlInput.type = "text";
    urlInput.readOnly = true;
    urlInput.value = absUrl;
    urlInput.className = "bp-codec-url";
    urlInput.addEventListener("focus", () => urlInput.select());

    const row = document.createElement("div");
    row.className = "bp-codec-actions";

    const isAndroidApp = !!(window.AndroidBridge && typeof window.AndroidBridge.openExternalPlayer === "function");
    let vlcBtn;
    if (isAndroidApp) {
      vlcBtn = document.createElement("button");
      vlcBtn.type = "button";
      vlcBtn.className = "bp-filebar-btn";
      vlcBtn.textContent = "用系统播放器打开";
      vlcBtn.addEventListener("click", () => window.AndroidBridge.openExternalPlayer(absUrl));
    } else {
      vlcBtn = document.createElement("a");
      vlcBtn.className = "bp-filebar-btn";
      vlcBtn.href = "vlc://" + absUrl;
      vlcBtn.textContent = "在 VLC 中播放";
    }

    const copyBtn = document.createElement("button");
    copyBtn.type = "button";
    copyBtn.className = "bp-filebar-btn";
    copyBtn.textContent = "复制流地址";
    copyBtn.addEventListener("click", () => {
      navigator.clipboard.writeText(absUrl).then(() => {
        butterup.toast({
          message: "已复制流地址：打开 VLC → 媒体 → 打开网络串流，粘贴后点播放",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "success",
        });
      });
    });

    row.append(vlcBtn, copyBtn);
    if (!opts.hideTry) {
      const tryBtn = document.createElement("button");
      tryBtn.type = "button";
      tryBtn.className = "bp-filebar-btn";
      tryBtn.textContent = "仍然尝试在浏览器直接播放";
      tryBtn.addEventListener("click", () => playVideoFile(file.index, true));
      row.append(tryBtn);
    }

    panel.append(title, desc, urlInput, row);
    const bar = document.querySelector("#video-file-bar");
    if (bar && bar.parentNode === stage) bar.insertAdjacentElement("afterend", panel);
    else stage.prepend(panel);
  };

  async function playVideoFile(fileIndex, forceDirect) {
    const seq = ++playbackSeq;
    const sessionId = currentSessionId;
    const file = currentFiles.find((f) => f.index === fileIndex);
    if (!file) return;

    const stage = ensurePlayerStage();
    if (player) {
      try { player.dispose(); } catch (_) {}
      player = null;
    }
    removeExternalPanel();
    stage.innerHTML = "";

    renderVideoPicker(
      stage,
      file.index,
      file.name.split("/").pop() + " (" + formatBytes(file.size) + ")"
    );

    // Android 独立版：用内置原生播放器（ijkplayer）播放，不走浏览器解码
    if (window.AndroidBridge && typeof window.AndroidBridge.playVideo === "function") {
      const streamUrl = location.origin + "/api/v1/torrent/" + sessionId + "/stream/" + file.index;
      window.AndroidBridge.playVideo(streamUrl, file.name.split("/").pop());
      const hint = document.createElement("p");
      hint.className = "bp-status-text";
      hint.textContent = "已用内置播放器打开：" + file.name.split("/").pop() + "（返回本页可切换其它文件）";
      stage.appendChild(hint);
      return;
    }

    const statusEl = document.createElement("p");
    statusEl.className = "bp-status-text";
    statusEl.textContent = "正在解析文件信息（首次需要下载文件头尾数据）… 已等待 0s";
    stage.appendChild(statusEl);
    const tStart = Date.now();
    const probeProgress = setInterval(() => {
      statusEl.textContent = "正在解析文件信息（首次需要下载文件头尾数据）… 已等待 " + Math.floor((Date.now() - tStart) / 1000) + "s";
    }, 1000);

    const rawChosen = await pickSource(sessionId, file);
    clearInterval(probeProgress);
    if (seq !== playbackSeq) return; // user switched to another file meanwhile
    currentChosenRef = rawChosen;
    statusEl.remove();
    pollSessionStats(document.querySelector("#video-file-bar .bp-filebar-stats"));

    if (rawChosen.mode === "unsupported" && !forceDirect) {
      renderCodecPanel(stage, rawChosen, file);
      return;
    }
    const chosen = forceDirect
      ? {
          mode: "direct",
          src: "/api/v1/torrent/" + sessionId + "/stream/" + file.index,
          type: guessMime(file.name),
          directUrl: "/api/v1/torrent/" + sessionId + "/stream/" + file.index,
          probe: rawChosen.probe || null,
          video: rawChosen.video || null,
        }
      : rawChosen;

    const subtitles = buildSubtitleTracksFor(file, currentOrderedVideos.length > 1);
    const vidElm = document.createElement("video");
    vidElm.setAttribute("id", "video-player");
    vidElm.setAttribute("class", "video-js mt-4 w-full");
    stage.appendChild(vidElm);

    player = videojs(
      "video-player",
      {
        fluid: true,
        controls: true,
        autoplay: true,
        preload: "auto",
        sources: [{ src: chosen.src, type: chosen.type, label: file.name }],
        tracks: subtitles,
        html5: { nativeTextTracks: false },
        plugins: {
          hotkeys: {
            volumeStep: 0.1,
            seekStep: 5,
            enableModifiersForNumbers: false,
            enableVolumeScroll: false,
          },
        },
      },
      function () {
        player = this;
        player.on("error", () => {
          const mediaError = player.error();
          console.error(mediaError);
          const codecName = chosen.video
            ? chosen.video.codec.toUpperCase() + " video"
            : "this video's codec";
          const messages = {
            1: "视频加载被中断",
            2: "获取视频流时网络出错",
            3: "浏览器无法解码 " + codecName,
            4: "浏览器不支持此视频格式",
          };
          butterup.toast({
            message:
              (mediaError && (messages[mediaError.code] || mediaError.message)) ||
              "播放出错：" + file.name.split("/").pop(),
            location: "top-right",
            icon: true,
            dismissable: true,
            type: "error",
          });
          if (mediaError && (mediaError.code === 3 || mediaError.code === 4)) {
            renderCodecPanel(stage, { ...chosen, mode: "unsupported" }, file, { playError: true, hideTry: true });
          }
        });
      }
    );
    player.doubleTapFF();
    setupChosenPlayback(chosen);

    document.querySelector("#video-player").style.display = "block";
    const subtitleUploadWrapper = document.querySelector("#subtitle-upload-wrapper");
    subtitleUploadWrapper.classList.remove("hidden");
    stage.parentNode.insertBefore(subtitleUploadWrapper, stage.nextSibling);

    const playPromise = player.play();
    if (playPromise && playPromise.catch) playPromise.catch(() => {});
    if (chosen.probeTimedOut) {
      renderCodecPanel(stage, chosen, file, { timeoutNote: true, hideTry: true });
    }

    if (seq === playbackSeq) {
      setTimeout(() => {
        stage.scrollIntoView({ behavior: "smooth", block: "start" });
      }, 100);
    }
  }

  let currentChosenRef = null;

  async function startPlayback(forceFirstDirect) {
    const magnetInput = document.querySelector("#magnet");
    const magnet = magnetInput.value.trim();

    if (!magnet) {
      butterup.toast({
        message: "请输入磁力链接",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
      return;
    }

    const seq = ++playbackSeq;
    const stage = ensurePlayerStage();
    if (player) {
      try { player.dispose(); } catch (_) {}
      player = null;
    }
    removeExternalPanel();
    stage.innerHTML = "";

    const statusEl = document.createElement("p");
    statusEl.className = "bp-status-text";
    statusEl.textContent = "\u6b63\u5728\u83b7\u53d6\u79cd\u5b50\u5143\u6570\u636e\u2026 \u5df2\u7b49\u5f85 0s\uff08\u88f8\u78c1\u94fe\u4f1a\u81ea\u52a8\u8865\u5145\u516c\u5171 tracker\uff09";
    stage.appendChild(statusEl);
    const t0 = Date.now();
    const progressTimer = setInterval(() => {
      const sec = Math.floor((Date.now() - t0) / 1000);
      statusEl.textContent =
        "\u6b63\u5728\u83b7\u53d6\u79cd\u5b50\u5143\u6570\u636e\u2026 \u5df2\u7b49\u5f85 " + sec + "s\uff08\u88f8\u78c1\u94fe\u4f1a\u81ea\u52a8\u8865\u5145\u516c\u5171 tracker\uff09";
    }, 1000);

    const btn = form.querySelector("button[type=submit]");
    btn.setAttribute("disabled", "disabled");
    btn.innerHTML = "";
    btn.classList.add("loader");

    try {
      const ctrl = new AbortController();
      const timeout = setTimeout(() => ctrl.abort(), 210000);
      let res;
      try {
        res = await fetch("/api/v1/torrent/add", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ magnet }),
          signal: ctrl.signal,
        });
      } finally {
        clearTimeout(timeout);
      }

      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        throw new Error(data.error || "添加种子失败");
      }
      if (data.magnet && data.magnet !== magnet) {
        magnetInput.value = data.magnet; // show the effective magnet (with trackers) for easy reuse
      }

      statusEl.textContent = "\u5143\u6570\u636e\u5df2\u5230\u4f4d\uff0c\u6b63\u5728\u8bfb\u53d6\u6587\u4ef6\u5217\u8868\u2026";
      const filesRes = await fetch("/api/v1/torrent/" + data.sessionId);
      const files = await filesRes.json();
      if (!filesRes.ok) throw new Error(files.error || "获取文件列表失败");
      if (seq !== playbackSeq) return;

      const videoFiles = files.filter((f) => VIDEO_FILE_RE.test(f.name));
      if (!videoFiles.length) {
        throw new Error("\u8fd9\u4e2a\u79cd\u5b50\u6ca1\u6709\u53ef\u64ad\u653e\u7684\u89c6\u9891\u6587\u4ef6\uff08\u5171 " + files.length + " \u4e2a\u6587\u4ef6\uff09");
      }

      currentSessionId = data.sessionId;
      currentFiles = files;
      const maxSize = Math.max(...videoFiles.map((f) => f.size));
      let suspects = new Set(videoFiles.filter((f) => isSuspectVideo(f, maxSize)).map((f) => f.index));
      if (suspects.size === videoFiles.length) suspects = new Set();
      currentSuspectSet = suspects;

      const sortedAll = [...videoFiles].sort(naturalCompare);
      currentOrderedVideos = [
        ...sortedAll.filter((f) => !suspects.has(f.index)),
        ...sortedAll.filter((f) => suspects.has(f.index)),
      ];

      resetPlayButtons();
      await playVideoFile(currentOrderedVideos[0].index, forceFirstDirect);
    } catch (err) {
      if (seq !== playbackSeq) return;
      butterup.toast({
        message: err.name === "AbortError" ? "等待种子元数据超时" : err.message,
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
      statusEl.textContent = "\u52a0\u8f7d\u5931\u8d25\uff1a" + (err.name === "AbortError" ? "超时" : err.message);
      resetPlayButtons();
    } finally {
      clearInterval(progressTimer);
    }
  }

  // create switch button
  const switchInputs = document.querySelectorAll(".switchInput");
  switchInputs.forEach((input) => {
    input.querySelector("input").addEventListener("change", (e) => {
      const dot = e.target.parentElement.querySelector(".dot");
      const wrapper = e.target.parentElement.querySelector(".switch-wrapper");
      if (e.target.checked) {
        dot.classList.add("translate-x-full", "!bg-muted");
        wrapper.classList.add("bg-primary");
      } else {
        dot.classList.remove("translate-x-full", "!bg-muted");
        wrapper.classList.remove("bg-primary");
      }
    });
  });

  document.querySelector("#settings-btn").addEventListener("click", () => {
    document.querySelector("#settings-model").classList.toggle("hidden");
  });

  document.querySelectorAll(".close-settings").forEach((el) => {
    el.addEventListener("click", () => {
      document.querySelector("#settings-model").classList.toggle("hidden");
      document.querySelector("#proxy-result").classList.remove("flex");
    document.querySelector("#proxy-result").classList.add("hidden");
    });
  });

  document.querySelectorAll(".tab-btn").forEach((el) => {
    el.addEventListener("click", () => {
      const tabIndex = el.getAttribute("data-index");
      document.querySelectorAll(".tab").forEach((tab) => {
        const index = tab.getAttribute("data-tab");
        if (index === tabIndex) {
          tab.classList.remove("hidden");
          document.querySelectorAll(".tab-btn").forEach((el) => {
            el.classList.remove("bg-primary", "text-primary-foreground");
            el.classList.add("bg-muted");
          });
          el.classList.add("bg-primary", "text-primary-foreground");
        } else {
          tab.classList.add("hidden");
        }
      });
    });
  });

  const formatBytes = (n) => {
    if (!n) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    const i = Math.min(
      Math.floor(Math.log(n) / Math.log(1024)),
      units.length - 1
    );
    return `${(n / 1024 ** i).toFixed(i ? 2 : 0)} ${units[i]}`;
  };

  const refreshMaintenance = async () => {
    try {
      const [sessionList, logs] = await Promise.all([
        fetch("/api/v1/sessions").then((r) => r.json()),
        fetch("/api/v1/logs").then((r) => r.json()),
      ]);

      const statsEl = document.querySelector("#session-stats");
      statsEl.textContent = "";
      if (!sessionList.length) {
        statsEl.textContent = "暂无活动会话";
      } else {
        sessionList.forEach((s) => {
          const line = document.createElement("div");
          const pct = s.size ? Math.round((s.complete / s.size) * 100) : 0;
          line.textContent = `${s.name}：已下载 ${pct}%（共 ${formatBytes(
            s.size
          )}），${s.peers} 个连接`;
          statsEl.appendChild(line);
        });
      }

      const logEl = document.querySelector("#log-output");
      logEl.textContent = (logs.lines || []).join("\n") || "暂无日志";
      logEl.scrollTop = logEl.scrollHeight;
    } catch (err) {
      console.error("Failed to refresh maintenance info:", err);
    }
  };

  document
    .querySelector('.tab-btn[data-index="3"]')
    .addEventListener("click", refreshMaintenance);
  document
    .querySelector("#refresh-maintenance")
    .addEventListener("click", refreshMaintenance);

  document.querySelector("#copy-logs").addEventListener("click", () => {
    navigator.clipboard
      .writeText(document.querySelector("#log-output").textContent)
      .then(() => {
        butterup.toast({
          message: "日志已复制到剪贴板",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "success",
        });
      });
  });

  document.querySelector("#purge-cache").addEventListener("click", async () => {
    if (!confirm("确定要停止所有种子会话并删除全部已下载数据吗？")) {
      return;
    }
    const btn = document.querySelector("#purge-cache");
    btn.setAttribute("disabled", "disabled");
    try {
      const res = await fetch("/api/v1/cache/purge", { method: "POST" });
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data.error || "清空缓存失败");
      }
      butterup.toast({
        message: `缓存已清空，释放了 ${data.freed}`,
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "success",
      });
      refreshMaintenance();
    } catch (err) {
      butterup.toast({
        message: err.message || "清空缓存失败",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
    } finally {
      btn.removeAttribute("disabled");
    }
  });

  function generatePagination(currentPage, pageSize, total, target) {
    const pagination = document.querySelector(target);
    if (!pagination) return;
    pagination.classList.remove("hidden");
    pagination.innerHTML = "";
    const totalPages = Math.ceil(total / pageSize);
    const startPage = Math.max(1, currentPage - 2);
    const endPage = Math.min(totalPages, currentPage + 2);

    for (let i = startPage; i <= endPage; i++) {
      const pageButton = document.createElement("button");
      pageButton.textContent = i;
      pageButton.classList.add("page-button");
      if (i === currentPage) {
        pageButton.classList.add("active");
      }
      pageButton.addEventListener("click", () => {
        searchPage = i;
        updateSearchResults();
      });
      pagination.appendChild(pageButton);
    }
    const prevButton = document.createElement("button");
    prevButton.innerHTML = `<svg stroke="currentColor" fill="currentColor" stroke-width="0" viewBox="0 0 20 20" aria-hidden="true" height="1em" width="1em" xmlns="http://www.w3.org/2000/svg"><path fill-rule="evenodd" d="M4.72 9.47a.75.75 0 0 0 0 1.06l4.25 4.25a.75.75 0 1 0 1.06-1.06L6.31 10l3.72-3.72a.75.75 0 1 0-1.06-1.06L4.72 9.47Zm9.25-4.25L9.72 9.47a.75.75 0 0 0 0 1.06l4.25 4.25a.75.75 0 1 0 1.06-1.06L11.31 10l3.72-3.72a.75.75 0 0 0-1.06-1.06Z" clip-rule="evenodd"></path></svg>`;
    prevButton.classList.add("page-button");
    prevButton.disabled = currentPage === 1;
    prevButton.addEventListener("click", () => {
      if (currentPage > 1) {
        searchPage--;
        updateSearchResults();
      }
    });
    pagination.prepend(prevButton);
    const nextButton = document.createElement("button");
    nextButton.innerHTML = `<svg stroke="currentColor" fill="currentColor" stroke-width="0" viewBox="0 0 20 20" aria-hidden="true" height="1em" width="1em" xmlns="http://www.w3.org/2000/svg"><path fill-rule="evenodd" d="M15.28 9.47a.75.75 0 0 1 0 1.06l-4.25 4.25a.75.75 0 1 1-1.06-1.06L13.69 10 9.97 6.28a.75.75 0 0 1 1.06-1.06l4.25 4.25ZM6.03 5.22l4.25 4.25a.75.75 0 0 1 0 1.06l-4.25 4.25a.75.75 0 0 1-1.06-1.06L8.69 10 4.97 6.28a.75.75 0 0 1 1.06-1.06Z" clip-rule="evenodd"></path></svg>`;
    nextButton.classList.add("page-button");
    nextButton.disabled = currentPage === totalPages;
    nextButton.addEventListener("click", () => {
      if (currentPage < totalPages) {
        searchPage++;
        updateSearchResults();
      }
    });
    pagination.appendChild(nextButton);
  }

  let searchData = [];
  let searchPage = 1;
  let searchPageSize = 5;

  const updateSearchResults = () => {
    const searchPagination = document.querySelector("#search-pagination");
    const searchResults = document.querySelector("#search-result");
    searchResults.classList.remove("hidden");
    searchResults.querySelector("tbody").innerHTML = "";
    searchResults.querySelector("tfoot").classList.add("hidden");
    if (searchData.length === 0) {
      searchResults.querySelector("tfoot").classList.remove("hidden");
      return;
    }

    const start = (searchPage - 1) * searchPageSize;
    const end = start + searchPageSize;
    const results = searchData.slice(start, end);
    results.forEach((result) => {
      // indexer data is untrusted, build with textContent
      const row = document.createElement("tr");
      [
        result.title,
        result.indexer,
        result.size,
        `${result.leechers}/${result.seeders}`,
      ].forEach((text) => {
        const td = document.createElement("td");
        td.textContent = text ?? "";
        row.appendChild(td);
      });
      const actionTd = document.createElement("td");
      const watchBtn = document.createElement("button");
      watchBtn.type = "button";
      watchBtn.className = "btn small play-torrent";
      watchBtn.dataset.magnet = result.downloadUrl || result.magnetUrl || "";
      watchBtn.textContent = "观看";
      actionTd.appendChild(watchBtn);
      row.appendChild(actionTd);
      searchResults.querySelector("tbody").appendChild(row);
    });

    // Generate pagination
    const totalResults = searchData.length;
    const totalPages = Math.ceil(totalResults / searchPageSize);
    generatePagination(
      searchPage,
      searchPageSize,
      totalResults,
      "#search-pagination"
    );

    // Add event listener to each play button
    searchResults.querySelectorAll(".play-torrent").forEach((el) => {
      el.addEventListener("click", async (e) => {
        const magnet = e.target.getAttribute("data-magnet");
        document.querySelector("#magnet").value = magnet;
        startPlayback();
        e.target.setAttribute("disabled", "disabled");
        e.target.innerHTML = "";
        e.target.classList.add("loader");
      });
    });
  };

  document.querySelector("#search-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const query = e.target.querySelector("#search").value;
    if (!query) {
      butterup.toast({
        message: "请输入搜索关键词",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
      return;
    }

    searchData = [];
    searchPage = 1;

    e.target
      .querySelector("button[type=submit]")
      .setAttribute("disabled", "disabled");
    e.target.querySelector("button[type=submit]").classList.add("loader");
    e.target.querySelector("button[type=submit]").innerHTML = "";
    const searchResults = document.querySelector("#search-result");

    searchResults.classList.add("hidden");
    document.querySelector("#search-pagination").classList.add("hidden");

    let apiUrl = "/api/v1/prowlarr/search";

    if (!settings?.enableProwlarr && settings?.enableJackett) {
      apiUrl = "/api/v1/jackett/search";
    }

    const timeoutMs = ((settings?.searchTimeoutSeconds || 30) + 5) * 1000;

    fetch(`${apiUrl}?q=${encodeURIComponent(query)}`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      signal: AbortSignal.timeout(timeoutMs),
    })
      .then(async (res) => {
        if (!res.ok) {
          const err = await res.json().catch(() => ({}));
          throw new Error(err.error || "搜索失败");
        }
        return res.json();
      })
      .then((data) => {
        if (data && typeof data === "object") {
          searchData = data;
        } else {
          searchData = [];
        }

        updateSearchResults();
      })
      .catch((error) => {
        console.error("There was a problem with the fetch operation:", error);
        butterup.toast({
          message: error.message || "搜索失败",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "error",
        });
      })
      .finally(() => {
        e.target
          .querySelector("button[type=submit]")
          .removeAttribute("disabled");
        e.target
          .querySelector("button[type=submit]")
          .classList.remove("loader");
        e.target.querySelector("button[type=submit]").innerHTML = "搜索";
      });
  });

  const testProwlarrConfig = async () => {
    const prowlarrHost = document.querySelector("#prowlarrHost").value;
    const prowlarrApiKey = document.querySelector("#prowlarrApiKey").value;
    const prowlarrTestBtn = document.querySelector("#test-prowlarr");

    if (!prowlarrHost || (!prowlarrApiKey && !settings?.prowlarrApiKeySet)) {
      butterup.toast({
        message: "请填写 Prowlarr 地址和 API 密钥",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
      return false;
    }

    prowlarrTestBtn.setAttribute("disabled", "disabled");
    prowlarrTestBtn.querySelector("span").innerHTML = "测试中…";
    
    const response = await fetch("/api/v1/prowlarr/test", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ prowlarrHost, prowlarrApiKey }),
    });

    const data = await response.json();
    if (!response.ok) {
      butterup.toast({
        message: data.error || "Prowlarr 连接测试失败",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
      prowlarrTestBtn.removeAttribute("disabled");
      prowlarrTestBtn.querySelector("span").innerHTML = "测试连接";
      return false;
    }

    butterup.toast({
      message: "Prowlarr 连接正常",
      location: "top-right",
      icon: true,
      dismissable: true,
      type: "success",
    });

    prowlarrTestBtn.removeAttribute("disabled");
    prowlarrTestBtn.querySelector("span").innerHTML = "测试连接";

    return true;
  }

  document.querySelector("#test-prowlarr").addEventListener("click", (e) => {
    testProwlarrConfig();
  });

  const testJackettConfig = async () => {
    const jackettHost = document.querySelector("#jackettHost").value;
    const jackettApiKey = document.querySelector("#jackettApiKey").value;
    const jackettTestBtn = document.querySelector("#test-jackett");

    if (!jackettHost || (!jackettApiKey && !settings?.jackettApiKeySet)) {
      butterup.toast({
        message: "请填写 Jackett 地址和 API 密钥",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
      return false;
    }

    jackettTestBtn.setAttribute("disabled", "disabled");
    jackettTestBtn.querySelector("span").innerHTML = "测试中…";
    
    const response = await fetch("/api/v1/jackett/test", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ jackettHost, jackettApiKey }),
    });

    const data = await response.json();
    if (!response.ok) {
      butterup.toast({
        message: data.error || "Jackett 连接测试失败",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
      jackettTestBtn.removeAttribute("disabled");
      jackettTestBtn.querySelector("span").innerHTML = "测试连接";
      return false;
    }

    butterup.toast({
      message: "Jackett 连接正常",
      location: "top-right",
      icon: true,
      dismissable: true,
      type: "success",
    });

    jackettTestBtn.removeAttribute("disabled");
    jackettTestBtn.querySelector("span").innerHTML = "测试连接";

    return true;
  }

  document.querySelector("#test-jackett").addEventListener("click", (e) => {
    testJackettConfig();
  });

  const testProxy = async () => {
    const proxyUrl = document.querySelector("#proxyUrl").value;
    const proxyBtn = document.querySelector("#test-proxy");

    if (!proxyUrl) {
      butterup.toast({
        message: "请输入代理地址",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
      return false;
    }

    proxyBtn.setAttribute("disabled", "disabled");
    proxyBtn.querySelector("span").innerHTML = "测试中…";

    const response = await fetch("/api/v1/proxy/test", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ proxyUrl }),
    });

    const data = await response.json();

    if (!response.ok) {
      butterup.toast({
        message: data.error || "代理连接测试失败",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
      proxyBtn.removeAttribute("disabled");
      proxyBtn.querySelector("span").innerHTML = "测试代理";
      return false;
    }

    butterup.toast({
      message: "代理可用",
      location: "top-right",
      icon: true,
      dismissable: true,
      type: "success",
    });

    proxyBtn.removeAttribute("disabled");
    proxyBtn.querySelector("span").innerHTML = "测试代理";

    if (data?.origin) {
      document.querySelector("#proxy-result").classList.remove("hidden");
      document.querySelector("#proxy-result").classList.add("flex");
      document.querySelector("#proxy-result .output-ip").innerHTML = data?.origin
    }

    return true;
  }

  document.querySelector("#test-proxy").addEventListener("click", () => {
    testProxy();
  });

  document
    .querySelector("#proxy-settings-form")
    .addEventListener("submit", async (e) => {
      e.preventDefault();
      const enableProxy = e.target.querySelector("#enableProxy").checked;
      const proxyUrl = e.target.querySelector("#proxyUrl").value;
      const submitButton = e.target.querySelector("button[type=submit]");

      submitButton.setAttribute("disabled", "disabled");

      if (enableProxy) {
        const isValid = await testProxy();
        if (!isValid) {
          submitButton.removeAttribute("disabled");
          return;
        }
      }

      submitButton.classList.add("loader");
      submitButton.innerHTML = "保存中…";

      const body = {
        enableProxy,
        proxyUrl,
      };

      const response = await fetch("/api/v1/settings/proxy", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      })

      const data = await response.json();

      if (!response.ok) {
        butterup.toast({
          message: data.error || "保存设置失败",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "error",
        });
      } else {
        butterup.toast({
          message: "代理设置已保存",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "success",
        });

        settings = {
          ...settings,
          enableProxy: body.enableProxy,
          proxyUrl: body.proxyUrl,
        };
      }

      submitButton.removeAttribute("disabled");
      submitButton.classList.remove("loader");
      submitButton.innerHTML = "保存设置";
    });

  document
    .querySelector("#prowlarr-settings-form")
    .addEventListener("submit", async (e) => {
      e.preventDefault();
      const enableProwlarr = e.target.querySelector("#enableProwlarr").checked;
      const prowlarrHost = e.target.querySelector("#prowlarrHost").value;
      const prowlarrApiKey = e.target.querySelector("#prowlarrApiKey").value;
      const submitButton = e.target.querySelector("button[type=submit]");

      submitButton.setAttribute("disabled", "disabled");

      if (enableProwlarr) {
        const isValid = await testProwlarrConfig();
        if (!isValid) {
          submitButton.removeAttribute("disabled");
          return;
        }
      }

      submitButton.classList.add("loader");
      submitButton.innerHTML = "保存中…";

      const body = {
        enableProwlarr,
        prowlarrHost,
        prowlarrApiKey,
        searchTimeoutSeconds:
          parseInt(e.target.querySelector("#prowlarrTimeout").value, 10) || 0,
        skipTlsVerify: e.target.querySelector("#prowlarrSkipTls").checked,
      };

      const response = await fetch("/api/v1/settings/prowlarr", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      })

      const data = await response.json();
      if (!response.ok) {
        butterup.toast({
          message: data.error || "保存设置失败",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "error",
        });
      } else {
        butterup.toast({
          message: "Prowlarr 设置已保存",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "success",
        });

        settings = {
          ...settings,
          enableProwlarr: body.enableProwlarr,
          prowlarrHost: body.prowlarrHost,
          prowlarrApiKeySet:
            !!body.prowlarrApiKey || settings?.prowlarrApiKeySet,
          searchTimeoutSeconds: body.searchTimeoutSeconds,
          skipTlsVerify: body.skipTlsVerify,
        };

        const prowlarrKeyInput = document.querySelector("#prowlarrApiKey");
        prowlarrKeyInput.value = "";
        if (settings.prowlarrApiKeySet) {
          prowlarrKeyInput.placeholder = "已保存（留空不修改）";
        }

        document.querySelector("#jackettTimeout").value =
          body.searchTimeoutSeconds || "";
        document.querySelector("#jackettSkipTls").checked = body.skipTlsVerify;

        // Check if Prowlarr or Jackett is enabled
        if (body?.enableProwlarr || settings?.enableJackett) {
          searchWrapper.classList.remove("hidden");
        } else {
          searchWrapper.classList.add("hidden");
        }
      }

      submitButton.removeAttribute("disabled");
      submitButton.classList.remove("loader");
      submitButton.innerHTML = "保存设置";
    });

  document
  .querySelector("#jackett-settings-form")
  .addEventListener("submit", async (e) => {
    e.preventDefault();
    const enableJackett = e.target.querySelector("#enableJackett").checked;
    const jackettHost = e.target.querySelector("#jackettHost").value;
    const jackettApiKey = e.target.querySelector("#jackettApiKey").value;
    const submitButton = e.target.querySelector("button[type=submit]");

    submitButton.setAttribute("disabled", "disabled");

    if (enableJackett) {
      const isValid = await testJackettConfig();
      if (!isValid) {
        submitButton.removeAttribute("disabled");
        return;
      }
    }

    submitButton.classList.add("loader");
    submitButton.innerHTML = "保存中…";

    const body = {
      enableJackett,
      jackettHost,
      jackettApiKey,
      searchTimeoutSeconds:
        parseInt(e.target.querySelector("#jackettTimeout").value, 10) || 0,
      skipTlsVerify: e.target.querySelector("#jackettSkipTls").checked,
    };

    const response = await fetch("/api/v1/settings/jackett", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    })

    const data = await response.json();
    if (!response.ok) {
      butterup.toast({
        message: data.error || "保存设置失败",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "error",
      });
    } else {
      butterup.toast({
        message: "Jackett 设置已保存",
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "success",
      });

      settings = {
        ...settings,
        enableJackett: body.enableJackett,
        jackettHost: body.jackettHost,
        jackettApiKeySet: !!body.jackettApiKey || settings?.jackettApiKeySet,
        searchTimeoutSeconds: body.searchTimeoutSeconds,
        skipTlsVerify: body.skipTlsVerify,
      };

      const jackettKeyInput = document.querySelector("#jackettApiKey");
      jackettKeyInput.value = "";
      if (settings.jackettApiKeySet) {
        jackettKeyInput.placeholder = "已保存（留空不修改）";
      }

      document.querySelector("#prowlarrTimeout").value =
        body.searchTimeoutSeconds || "";
      document.querySelector("#prowlarrSkipTls").checked = body.skipTlsVerify;

      // Check if Prowlarr or Jackett is enabled
      if (body?.enableJackett || settings?.enableProwlarr) {
        searchWrapper.classList.remove("hidden");
      } else {
        searchWrapper.classList.add("hidden");
      }
    }

    submitButton.removeAttribute("disabled");
    submitButton.classList.remove("loader");
    submitButton.innerHTML = "保存设置";
  });

  const playTorrentFile = (file) => {
    const formData = new FormData();
    formData.append("torrent", file);

    fetch("/api/v1/torrent/convert", {
      method: "POST",
      body: formData,
    })
      .then(async (res) => {
        if (!res.ok) {
          const err = await res.json();
          throw new Error(err.error || "上传种子文件失败");
        }
        return res.json();
      })
      .then((data) => {
        document.querySelector("#magnet").value = data.magnet;
        startPlayback();
      })
      .catch((error) => {
        console.error("There was a problem with the fetch operation:", error);
        butterup.toast({
          message: error.message || "上传种子文件失败",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "error",
        });
      });
  };

  document.querySelector("#torrent_file").addEventListener("change", (e) => {
    const file = e.target.files[0];
    if (file) {
      playTorrentFile(file);
    }
  });

  // subtitle upload stays entirely in the browser
  const srtToVtt = (srt) => {
    const text = srt.replace(/^\uFEFF/, "").replace(/\r\n/g, "\n");
    let vtt = "WEBVTT\n\n";
    text.split("\n\n").forEach((block) => {
      const lines = block.trim().split("\n");
      if (!lines.length || !lines[0]) return;
      if (/^\d+$/.test(lines[0].trim())) lines.shift();
      if (!lines.length || !lines[0].includes("-->")) return;
      vtt +=
        lines[0].replace(/,/g, ".") + "\n" + lines.slice(1).join("\n") + "\n\n";
    });
    return vtt;
  };

  document
    .querySelector("#subtitle-file")
    .addEventListener("change", async (e) => {
      const file = e.target.files[0];
      e.target.value = "";
      if (!file || !player) {
        return;
      }

      const text = await file.text();
      const vtt = file.name.toLowerCase().endsWith(".vtt")
        ? text
        : srtToVtt(text);
      const blobUrl = URL.createObjectURL(
        new Blob([vtt], { type: "text/vtt" })
      );

      const langMatch = file.name.match(/\.([a-z]{2,3})\.(srt|vtt)$/i);
      const label = file.name.replace(/\.(srt|vtt)$/i, "") || "已上传";
      const added = player.addRemoteTextTrack(
        {
          kind: "subtitles",
          src: blobUrl,
          srclang: langMatch ? langMatch[1] : "en",
          label: label,
        },
        false
      );

      const tracks = player.textTracks();
      for (let i = 0; i < tracks.length; i++) {
        tracks[i].mode = tracks[i] === added.track ? "showing" : "disabled";
      }

      butterup.toast({
        message: `Subtitle "${label}" added`,
        location: "top-right",
        icon: true,
        dismissable: true,
        type: "success",
      });
    });

  const torrentFileWrapper = document.querySelector("#torrent_file_wrapper");
  torrentFileWrapper.addEventListener("dragenter", (e) => {
    e.preventDefault();
    e.stopPropagation();
    torrentFileWrapper.classList.add("drag-over");
  });
  torrentFileWrapper.addEventListener("dragover", (e) => {
    e.preventDefault();
    e.stopPropagation();
  });
  torrentFileWrapper.addEventListener("dragleave", (e) => {
    e.preventDefault();
    e.stopPropagation();
    torrentFileWrapper.classList.remove("drag-over");
  });
  torrentFileWrapper.addEventListener("drop", (e) => {
    e.preventDefault();
    e.stopPropagation();
    torrentFileWrapper.classList.remove("drag-over");
    const files = e.dataTransfer.files;
    if (files.length > 0) {
      const file = files[0];
      if (file.name.endsWith(".torrent")) {
        playTorrentFile(file);
      } else {
        butterup.toast({
          message: "请拖入 .torrent 种子文件",
          location: "top-right",
          icon: true,
          dismissable: true,
          type: "error",
        });
      }
    }
  });

  // fetch settings
  fetch("/api/v1/settings")
    .then((res) => {
      if (!res.ok) {
        throw new Error("Network response was not ok");
      }
      return res.json();
    })
    .then((data) => {
      settings = data;
      document.querySelector("#enableProxy").checked = data.enableProxy;
      document.querySelector("#proxyUrl").value = data.proxyUrl || "";
      document.querySelector("#enableProwlarr").checked =
        data.enableProwlarr || false;
      document.querySelector("#prowlarrHost").value = data.prowlarrHost || "";
      document.querySelector("#enableJackett").checked =
        data.enableJackett || false;
      document.querySelector("#jackettHost").value = data.jackettHost || "";

      // a blank key field means keep the saved one
      const prowlarrKeyInput = document.querySelector("#prowlarrApiKey");
      prowlarrKeyInput.value = "";
      prowlarrKeyInput.placeholder = data.prowlarrApiKeySet
        ? "已保存（留空不修改）"
        : "填写 Prowlarr 的 API 密钥";
      const jackettKeyInput = document.querySelector("#jackettApiKey");
      jackettKeyInput.value = "";
      jackettKeyInput.placeholder = data.jackettApiKeySet
        ? "已保存（留空不修改）"
        : "填写 Jackett 的 API 密钥";

      const timeoutValue = data.searchTimeoutSeconds || "";
      document.querySelector("#prowlarrTimeout").value = timeoutValue;
      document.querySelector("#jackettTimeout").value = timeoutValue;
      document.querySelector("#prowlarrSkipTls").checked =
        data.skipTlsVerify || false;
      document.querySelector("#jackettSkipTls").checked =
        data.skipTlsVerify || false;

      // Set switch button state
      const switchInputs = document.querySelectorAll(".switchInput");
      switchInputs.forEach((input) => {
        const dot = input.querySelector(".dot");
        const wrapper = input.querySelector(".switch-wrapper");
        if (input.querySelector("input").checked) {
          dot.classList.add("translate-x-full", "!bg-muted");
          wrapper.classList.add("bg-primary");
        } else {
          dot.classList.remove("translate-x-full", "!bg-muted");
          wrapper.classList.remove("bg-primary");
        }
      });

      // Check if Prowlarr or Jackett is enabled
      if (data?.enableProwlarr || data?.enableJackett) {
        searchWrapper.classList.remove("hidden");
      } else {
        searchWrapper.classList.add("hidden");
      }
    })
    .catch((error) => {
      console.error("There was a problem with the fetch operation:", error);
    });

  // Android app: show "检查更新" entry in settings modal when running inside the app
  if (window.AndroidBridge && typeof window.AndroidBridge.checkUpdate === "function") {
    const updBtn = document.querySelector("#android-check-update");
    if (updBtn) {
      updBtn.style.display = "inline-block";
      updBtn.addEventListener("click", () => window.AndroidBridge.checkUpdate());
    }
  }

  // Auto-play when opened via ?torrent=... (inline head script fills #magnet on DOMContentLoaded)
  const initialTorrent = new URLSearchParams(window.location.search).get("torrent");
  if (initialTorrent) {
    const autoDirect = new URLSearchParams(window.location.search).get("direct") === "1";
    setTimeout(() => startPlayback(autoDirect), 300);
  }
})();
