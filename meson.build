project(
  'streamplace',
  'c',
  'cpp',
  default_options: {
    'cpp_std': 'c++11',
    'default_library': 'static',
    'auto_features': 'disabled',
    'force_fallback_for': 'gio-2.0,gstreamer-controller-1.0,gstreamer-app-1.0,gstreamer-pbutils-1.0,glib-2.0,gobject-2.0,gio-2.0,gio-unix-2.0,fdk-aac,zlib,libffi,pcre2,libpcre2-8,intl,proxy-libintl,x264,x265,vpx,SvtAv1Enc,freetype2,libpng,libjpeg,fontconfig,pango,opus,fribidi,harfbuzz,nettle,cairo,pixman,expat,openssl,dav1d,json-glib-1.0',
    'buildtype': 'debugoptimized',
    'prefix': meson.current_build_dir(), # otherwise mac meson will try and do /opt/homebrew sometimes
    'libdir': 'lib'
  },
)

env = {}
if get_option('default_library') == 'static'
  env = {
    'PKG_CONFIG_PATH': meson.current_build_dir() + '/meson-uninstalled',
  }
else
  env = {
    'PKG_CONFIG_PATH': meson.current_build_dir() + '/lib/pkgconfig',
  }
endif

GOOS = meson.get_external_property('GOOS', host_machine.system())
GOARCH = meson.get_external_property('GOARCH', host_machine.cpu())
if GOARCH == 'x86_64'
  GOARCH = 'amd64'
endif
if GOARCH == 'aarch64'
  GOARCH = 'arm64'
endif
if meson.is_cross_build()
  env += {
    'GOOS': GOOS,
    'GOARCH': GOARCH,
    'CGO_ENABLED': '1',
  }
endif

streamplace_deps = []
# if host_machine.system() == 'linux'
#   mistserver_proj = subproject(
#     'mistserver',
#     default_options: {
#       'APPNAME': 'MistServer',glib
#     },
#   )
#   mistserver = mistserver_proj.get_variable('libmistserver_dep')
#   streamplace_deps += mistserver
# endif

x264_proj = subproject(
  'x264',
  default_options: {},
)

proxy_libintl_proj = subproject(
  'proxy-libintl',
  default_options: {},
)

# The library behind FFmpeg's libdav1d decoder; its CLI and tests aren't needed.
dav1d_proj = subproject(
  'dav1d',
  default_options: {'enable_tools': false, 'enable_tests': false},
)

vpx_proj = subproject(
  'vpx',
  default_options: {
    'examples': 'disabled',
    'tools': 'disabled',
    'docs': 'disabled',
    'unit_tests': 'disabled',
    'vp8_encoder': 'enabled',
    'vp8_decoder': 'enabled',
    'vp9_encoder': 'enabled',
    'vp9_decoder': 'enabled',
  },
)

cmake = import('cmake')

use_shared_libs = get_option('default_library') == 'shared'

x265_cmake_opts = cmake.subproject_options()
x265_defs = {
  'ENABLE_SHARED': use_shared_libs,
  'ENABLE_CLI': false,
  'ENABLE_LIBNUMA': false,
  'ENABLE_TESTS': false,
  'CMAKE_DISABLE_FIND_PACKAGE_Git': true,
  'GIT_ARCHETYPE': '1',
}
if host_machine.cpu_family() == 'aarch64'
  if meson.is_cross_build()
    x265_defs += {'CROSS_COMPILE_ARM64': true}
  endif
  if not meson.get_compiler('cpp').has_argument('-march=armv9-a+i8mm+sve2')
    x265_defs += {'ENABLE_SVE2': false}
  endif
  if host_machine.system() == 'darwin'
    x265_defs += {'ENABLE_SVE': false, 'ENABLE_SVE2': false}
  endif
endif
x265_cmake_opts.add_cmake_defines(x265_defs)
x265_proj = cmake.subproject('x265', options: x265_cmake_opts)
x265_dep = x265_proj.dependency(use_shared_libs ? 'x265-shared' : 'x265-static')
meson.override_dependency('x265', x265_dep)

svtav1_cmake_opts = cmake.subproject_options()
svtav1_cmake_opts.add_cmake_defines({
  'BUILD_SHARED_LIBS': use_shared_libs,
  'BUILD_APPS': false,
  'BUILD_TESTING': false,
  'SVT_AV1_LTO': false,
  'EXCLUDE_HASH': true,
})
svtav1_proj = cmake.subproject('svt-av1', options: svtav1_cmake_opts)
svtav1_dep = declare_dependency(
  dependencies: [svtav1_proj.dependency('SvtAv1Enc')],
  version: '4.0.1',
)
meson.override_dependency('SvtAv1Enc', svtav1_dep)

ffmpeg_opts = {
  'aac_adtstoasc_bsf': 'enabled',
  'aac_decoder': 'enabled',
  'aac_latm_parser': 'enabled',
  'aac_parser': 'enabled',
  'aformat_filter': 'enabled',
  'aresample_filter': 'enabled',
  'asetnsamples_filter': 'enabled',
  'auto_features': 'enabled',
  'concat_demuxer': 'enabled',
  'concat_filter': 'enabled',
  'concat_protocol': 'enabled',
  'concatf_protocol': 'enabled',
  'extract_extradata_bsf': 'enabled',
  'fd_protocol': 'enabled',
  'fifo_muxer': 'enabled',
  'file_protocol': 'enabled',
  'flac_decoder': 'enabled',
  'flac_demuxer': 'enabled',
  'flac_muxer': 'enabled',
  'flac_parser': 'enabled',
  'flv_demuxer': 'enabled',
  'format_filter': 'enabled',
  'fps_filter': 'enabled',
  'gpl': 'enabled',
  'h264_cuvid_decoder': 'enabled',
  'h264_decoder': 'enabled',
  'h264_metadata_bsf': 'enabled',
  'h264_mp4toannexb_bsf': 'enabled',
  'h264_parser': 'enabled',
  'h264_redundant_pps_bsf': 'enabled',
  'hevc_cuvid_decoder': 'enabled',
  'hevc_decoder': 'enabled',
  'hevc_mp4toannexb_bsf': 'enabled',
  'hevc_muxer': 'enabled',
  'hevc_parser': 'enabled',
  'hls_muxer': 'enabled',
  'http_protocol': 'enabled',
  'hwdownload_filter': 'enabled',
  'image2_demuxer': 'enabled',
  'libxcb': 'enabled',
  'matroska_audio_muxer': 'enabled',
  'matroska_demuxer': 'enabled',
  'matroska_muxer': 'enabled',
  'mov_demuxer': 'enabled',
  'mp3_decoder': 'enabled',
  'mp3_demuxer': 'enabled',
  'mp3_muxer': 'enabled',
  'mp4_muxer': 'enabled',
  'mpegaudio_parser': 'enabled',
  'mpegts_demuxer': 'enabled',
  'mpegts_muxer': 'enabled',
  'network': 'enabled',
  'null_muxer': 'enabled',
  'opus_decoder': 'enabled',
  'opus_parser': 'enabled',
  'pipe_protocol': 'enabled',
  'png_decoder': 'enabled',
  'png_parser': 'enabled',
  'rtmp_protocol': 'enabled',
  'scale_filter': 'enabled',
  'segment_muxer': 'enabled',
  'stream_segment_muxer': 'enabled',
  'select_filter': 'enabled',
  'signature_filter': 'enabled',
  'tcp_protocol': 'enabled',
  'vorbis_decoder': 'enabled',
  'vorbis_parser': 'enabled',
  'vp8_cuvid_decoder': 'enabled',
  'vp8_decoder': 'enabled',
  'vp8_parser': 'enabled',
  'vp9_cuvid_decoder': 'enabled',
  'vp9_decoder': 'enabled',
  'vp9_parser': 'enabled',
  'wav_demuxer': 'enabled',
  'wav_muxer': 'enabled',
  'webm_muxer': 'enabled',
  'x86asm': 'enabled',
  'mov_muxer': 'enabled',
  'vp9_superframe_bsf': 'enabled',
  'vp9_superframe_split_bsf': 'enabled',
  'ac3_parser': 'enabled',
  'pgs_frame_merge_bsf': 'enabled',
  'libx264': 'enabled',
  'libx264_encoder': 'enabled',
  'libx264rgb_encoder': 'enabled',
  # AV1 decoding: avdec_libdav1d. gst-libav skips FFmpeg's native av1 decoder
  # (hardware only) and lib* decoders; see packagefiles/gstreamer-full/libav-dav1d.patch.
  'libdav1d': 'enabled',
  'libdav1d_decoder': 'enabled',
  'mpegtsraw_demuxer': 'enabled',
  'adts_muxer': 'enabled',
  'latm_muxer': 'enabled',
  'vvc_mp4toannexb_bsf': 'enabled',
}

if host_machine.system() != 'windows'
  ffmpeg_opts += {'nanosleep': 'enabled'}
endif

# Someday maybe once the meson port of ffmpeg supports cuda

# if host_machine.system() != 'darwin'
#   ffmpeg_opts += {
#     'ff_cuda_llvm': 'enabled',
#     'cuda': 'enabled',
#     'hwupload_cuda_filter': 'enabled',
#     'scale_cuda_filter': 'enabled',
#     # 'signature_cuda_filter': 'enabled',
#     'ffnvcodec': 'enabled',
#     'h264_nvenc_encoder': 'enabled',
#     'nvenc': 'enabled',
#     'nvdec': 'enabled',
#     'h264_nvdec_hwaccel': 'enabled',
#     'libdl': 'enabled',
#   }
# endif

ffmpeg_proj = subproject(
  'FFmpeg',
  # vvc seems to have problems building as a submodule?
  default_options: ffmpeg_opts,
)
avformat = ffmpeg_proj.get_variable('libavformat_dep')
avcodec = ffmpeg_proj.get_variable('libavcodec_dep')
avfilter = ffmpeg_proj.get_variable('libavfilter_dep')
avutil = ffmpeg_proj.get_variable('libavutil_dep')
streamplace_deps += [avformat, avfilter, avcodec]
meson.override_dependency('libavcodec', avcodec)
meson.override_dependency('libavfilter', avfilter)
meson.override_dependency('libavformat', avformat)
meson.override_dependency('libavutil', avutil)

gstreamer_proj = subproject(
  'gstreamer-full',
  default_options: {},
)

streamplace_deps += [
  dependency('gio-2.0'),
  dependency('gstreamer-controller-1.0'),
  dependency('gstreamer-app-1.0'),
  dependency('gstreamer-pbutils-1.0'),
  dependency('libffi'),
]

if get_option('default_library') == 'static'
  gst_full_dep = gstreamer_proj.get_variable('gst_full_dep')
  streamplace_deps += [
    gst_full_dep,
    dependency('gstplayback'),
  ]
endif

subdir('rust/streamplace-native')
env += {
  'CC': native_cc,
  'CXX': native_cpp,
  # This must precede the module's bundled -L flags. Intel macOS also needs
  # the explicit library: the published FFI has no darwin/amd64 cgo directive.
  'CGO_LDFLAGS': '-L' + native_libdir + ' -lmoq_ffi',
}

native_system_libs = []
if host_machine.system() == 'linux'
  # Exact archive lookup is atomic. Meson deduplicates/reorders separate
  # -Bstatic/-lstdc++/-Bdynamic arguments, which can silently select the DSO.
  native_system_libs = ['-ldl', '-lm', '-lpthread', '-lrt', '-lutil', '-l:libstdc++.a']
  env += {
    'CGO_LDFLAGS': '-L' + native_libdir + ' -lmoq_ffi -Wl,-Bstatic -lstdc++ -Wl,-Bdynamic',
  }
elif host_machine.system() == 'darwin'
  native_system_libs = ['-lc++', '-lobjc', '-liconv']
  env += {
    'MACOSX_DEPLOYMENT_TARGET': '12.3',
    'CGO_CFLAGS': '-mmacosx-version-min=12.3',
    'CGO_LDFLAGS': '-L' + native_libdir + ' -lmoq_ffi -mmacosx-version-min=12.3',
  }
elif host_machine.system() == 'windows'
  # GNU import libs, not the published MSVC archive/legacy_stdio_definitions.
  # AWS-LC's MinGW backend uses pthread TLS/rwlocks; bundle winpthreads too.
  native_system_libs = ['-lws2_32', '-luserenv', '-lbcrypt', '-lntdll', '-ldbghelp', '-ladvapi32', '-lcrypt32', '-liphlpapi', '-l:libstdc++.a', '-l:libwinpthread.a', '-static-libgcc']
  env += {
    'CGO_LDFLAGS': '-L' + native_libdir + ' -lmoq_ffi -Wl,-Bstatic -lstdc++ -lwinpthread -Wl,-Bdynamic -static-libgcc',
  }
endif
streamplace_deps += declare_dependency(link_args: native_system_libs)

if host_machine.system() == 'darwin'
  streamplace_deps += [
    dependency(
      'appleframeworks',
      modules: [
        'CoreFoundation', 'Security', 'SystemConfiguration', 'CoreServices',
        'Foundation', 'AVFoundation', 'CoreMedia', 'CoreVideo', 'VideoToolbox',
        'ScreenCaptureKit', 'CoreGraphics', 'CoreAudio', 'Metal',
      ],
    ),
  ]
endif
if host_machine.system() == 'windows'
  add_project_link_arguments(
    [
      '-lntdll',
      '-luserenv',
      '-lcrypt32',
      '-lbcrypt',
      '-static-libstdc++',
      '-static-libgcc',
    ],
    language: ['c', 'cpp'],
  )
endif

pkg = import('pkgconfig')
pkg.generate(
  name: 'streamplacedeps',
  libraries: [streamplace_native_dep, streamplace_deps],
  description: 'all streamplace dependencies bundled for easy inclusion',
)

# dummy executable that we use as a target to convince meson to build all the streamplace dependencies
executable(
  'streamplacedeps',
  ['cmd/streamplace/empty.c'],
  dependencies: [
    streamplace_deps,
  ],
  link_with: [streamplace_native_dep],
  install_tag: 'streamplacedeps',
)

if get_option('default_library') == 'static'
  prog_go = find_program('go')

  flagbuilder = custom_target(
    'flagbuilder',
    input: ['pkg/config/git/git.go'],
    output: ['flagbuilder'],
    command: [prog_go, 'build', '-o', '@OUTPUT0@', '@INPUT@'],
    build_always_stale: true,
    env: {
      'CGO_ENABLED': '0',
    },
  )
  version_cmd = run_command(prog_go, 'run', 'pkg/config/git/git.go', '-v', check: true, env: {
    'CGO_ENABLED': '0',
  })
  version = version_cmd.stdout().strip()

  streamplace_go = custom_target(
    'streamplace.go',
    input: 'cmd/libstreamplace/streamplace.go',
    output: 'streamplace.go',
    command: ['cp', '@INPUT@', '@OUTPUT@'],
  )
  flags = custom_target(
    'flags',
    input: [],
    output: ['build-flags.go'],
    command: [flagbuilder, '-o', '@OUTPUT0@'],
    build_always_stale: true,
  )

  libstreamplace = custom_target(
    'libstreamplace',
    input: [streamplace_go, flags],
    output: ['streamplace.a', 'streamplace.h'],
    command: [
      prog_native_go,
      native_libdir,
      prog_go,
      'build',
      '-o', '@OUTPUT0@',
      '-buildmode', 'c-archive',
      '-ldflags', '-extld=' + native_linker,
      '-tags', 'netgo,static,mainnet',
      '@INPUT@',
    ],
    build_always_stale: true,
    env: env,
    depends: [native_libs],
  )

  if build_machine.system() == 'linux' and host_machine.system() == 'darwin'
    # this only exists to convince meson to build all of the streamplace dependencies
    # the real binary comes from the `go build` command below
    cstreamplace = executable(
      'cstreamplace',
      ['cmd/streamplace/streamplace.c', libstreamplace],
      dependencies: [
        streamplace_deps,
      ],
      link_with: [streamplace_native_dep],
    )

    streamplace = custom_target(
      'streamplace',
      input: [cstreamplace, flags],
      output: ['streamplace'],
      command: [
        prog_native_go,
        native_libdir,
        prog_go,
        'build',
        '-ldflags', '-extld=' + native_linker,
        '-o', '@OUTPUT0@',
        '-tags', 'netgo,static,mainnet',
        'streamplace.go',
        '@INPUT1@'
      ],
      build_always_stale: true,
      env: env,
    )
  else
    streamplace = executable(
      'streamplace',
      ['cmd/streamplace/streamplace.c', libstreamplace],
      dependencies: [
        streamplace_deps,
      ],
      link_with: [streamplace_native_dep],
    )
  endif


  if not meson.is_cross_build()
    test(
      'go-tests',
      prog_native_go,
      depends: [streamplace],
      env: env,
      verbose: true,
      timeout: 0,
      args: [
        native_libdir,
        prog_go.full_path(),
        'test',
        '-p', '1',
        '-timeout', '600s',
        '-ldflags', '-extld=' + native_linker,
        '@0@/pkg/...'.format(meson.current_source_dir()),
        '@0@/cmd/...'.format(meson.current_source_dir()),
      ],
    )
  endif

  if host_machine.system() == 'windows'
    prog_bash = find_program('bash', native: true)
    prog_zip = find_program('zip')
    archive_name = 'streamplace-' + version + '-' + GOOS + '-' + GOARCH + '.zip'
    custom_target(
      'archive',
      input: [streamplace],
      output: ['streamplace.zip'],
      # Desktop consumes the same linker output. Sign it before archiving
      # so both distributions get the same executable.
      command: [
        prog_bash, '-ec', '''
          signer="$1"
          zip="$2"
          archive="$3"
          binary="$4"
          if [ "${SP_WINDOWS_SIGN:-0}" = 1 ]; then
            bash "$signer" "$binary"
          fi
          rm -f "$archive"
          exec "$zip" "$archive" "$binary"
        ''',
        'archive', meson.project_source_root() / 'hack/sign-windows.sh',
        prog_zip, '../bin/' + archive_name, '@INPUT@',
      ],
      install: true,
      install_dir: './bin',
      build_by_default: false,
    )
  else
    prog_tar = find_program('tar')
    # archive_name = streamplace-$(VERSION)-$$GOOS-$$GOARCH.tar.gz
    archive_name = 'streamplace-' + version + '-' + GOOS + '-' + GOARCH + '.tar.gz'
    custom_target(
      'archive',
      input: [streamplace],
      output: ['streamplace.tar.gz'],
      command: [prog_tar, '-czvf', '../bin/' + archive_name, '@INPUT@'],
      install: true,
      install_dir: './bin',
      build_by_default: false,
    )
  endif
endif
