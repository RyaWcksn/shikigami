# Shikigami: a guardian spirit that keeps nudity out of your media share (Trakteer, Saweria, Tako)

Viewers see each media share overlay 2.5 s late. The app watches the
undelayed copy and, when it detects porn or hentai, blurs and mutes the delayed one before viewers see it.
It restores the overlay once the clip ends. Checking happens on your PC; no picture, donation or usage data is sent anywhere.
With a Trakteer 2.0 link, the app also connects to Trakteer with the token in that link, as the overlay in OBS does, to hear
when a donation comes in. Until then it takes no screenshots. Without that connection, and for other platforms, it takes one a second.

## Step 1: platform settings (do this first, no code)
In each dashboard (Saweria, Trakteer, Tako), open the media share settings and:
- Turn on manual approval or moderation if it is offered, so you approve each clip before it plays.
- Keep every media source on (YouTube, TikTok, Instagram, Reels, etc.). The watchdog checks the
  rendered overlay, so it works the same whichever site a clip comes from.
- Raise the minimum donation for media share.
- Fill the banned words list (it also covers the message and title text, which the app cannot see).

## Step 2: get OBS ready (once)
1. Close OBS and install two free plugins (OBS 31.1 or newer):
   - [Source Clone](https://obsproject.com/forum/resources/source-clone.1632/): run the installer.
   - [Dynamic Delay](https://obsproject.com/forum/resources/dynamic-delay.1035/): unzip it into the OBS folder
     (`C:\Program Files\obs-studio\` on Windows). Its 0.1.4 source does not compile against OBS 33 on Linux until
     `circlebuf` is renamed to `deque` in `dynamic-delay.c`.
2. In OBS: Tools > WebSocket Server Settings > tick **Enable WebSocket server**.
3. If your live scene already has a Trakteer, Saweria or Tako media share source, remove it. It would show clips unchecked.

## Step 3: use the app
1. Open OBS, then **Shikigami**. It is a single file; nothing else needs to sit next to it.
   - Windows: if you see "Windows protected your PC", click **More info > Run anyway** (the app is not signed).
   - Linux: a normal desktop (Ubuntu 22.04 or newer) already has what it needs.
2. Pick your platform, paste its overlay link, pick the scene your viewers see and click **Set it up for me**.
   The app creates every OBS source it needs. Repeat for each platform, and for each link if a platform gives you several.
   You do this once: the link is remembered, also after **Remove** (in `settings.json` on this PC only).
3. In OBS, drag `<platform> Media DELAYED` to where you want it. Never show the scene `Shikigami (never show this)`.
4. Click **Start protection** before every stream. Clips are only checked while it says **Protection is on**.
5. Send a test message from your platform's dashboard. It should appear about 2.5 s late.

Do not capture your whole screen while live: viewers could see OBS or Shikigami's own list of blurred clips.

A blocked clip is shown to viewers as a heavy blur, without sound. If OBS can't blur it, the app hides it instead.
If you turn the Dynamic Delay filter off and on while watching, click **Stop protection** and **Start protection** again.

Blocked clips appear in the app with a blurred thumbnail and a **Show this clip** button for mistakes.
Settings, blocked screenshots and the unpacked ONNX Runtime library (`runtime/`) are kept in `%APPDATA%\shikigami\` (`~/.config/shikigami/` on Linux).

## Making the OBS sources by hand
Under **Advanced settings** you can pick your own sources. You need a browser source outside every live scene, a
Source Clone of it (audio on, Sync Offset 2500 ms) in the live scene, and a Dynamic Delay filter on that clone.

## Build (developers)
```
./build.sh linux      # dist/shikigami-linux.tar.gz (needs Wayland, X11 and EGL dev files, see build.sh)
./build.sh windows    # dist/shikigami-windows.zip (needs mingw-w64 or zig, see build.sh)
go test -tags novulkan ./...  # tests, incl. model parity with the original TFLite model (run a build first: it fetches lib/)
```
For a quick dev build: `go build -tags novulkan -o shikigami .`. The window is drawn with [Gio](https://gioui.org) (`ui.go`);
`novulkan` makes it use OpenGL, so the Vulkan headers are not needed.

Every merge to `main` runs the tests, builds both packages and publishes them as a new test release
(`.github/workflows/release.yml`). If a test or build fails, nothing is published.

The delay is 2.5 s; the app writes it to the Dynamic Delay filter. Detection plus one screenshot round
takes well under 1 s, so that leaves a margin.

## Model
Detection uses the MobileNetV2 classifier from [GantMan/nsfw_model](https://github.com/GantMan/nsfw_model)
(MIT, see `third_party/nsfw_model-LICENSE.md`; keep that file with every copy of the app). It scores each frame as
drawings, hentai, neutral, porn or sexy; a clip is blocked when porn + hentai reaches the chosen sensitivity:
at once from 0.85, below that only when two checks in a row agree, so one odd video frame doesn't blur a clip.
Photos inside a donation card are also scored on their own, because the model misses them when they are a small part
of the frame. This needs a plain card background; a patterned theme can hide a photo from it.
`nsfw_mobilenet_v2.onnx` was converted from `saved_model.tflite` in release 1.2.0:
```
uv run --python 3.11 --with tensorflow-cpu==2.15.1 --with tf2onnx==1.16.1 --with 'numpy<2' \
  python -m tf2onnx.convert --tflite mobilenet_v2_140_224/saved_model.tflite --output nsfw_mobilenet_v2.onnx --opset 13
```

`testdata/astronaut.png` is the public-domain NASA portrait of Eileen Collins, as shipped with scikit-image.

## License
Shikigami is open source under the [MIT License](LICENSE). The bundled model and ONNX Runtime keep their own licenses
(`third_party/` in the source, next to the app in the downloads).
