import { MakerDeb } from "@electron-forge/maker-deb";
import { MakerDMG } from "@electron-forge/maker-dmg";
import { MakerSquirrel } from "@electron-forge/maker-squirrel";
import { MakerZIP } from "@electron-forge/maker-zip";
import { AutoUnpackNativesPlugin } from "@electron-forge/plugin-auto-unpack-natives";
import { FusesPlugin } from "@electron-forge/plugin-fuses";
import { WebpackPlugin } from "@electron-forge/plugin-webpack";
import { PublisherS3 } from "@electron-forge/publisher-s3";
import type {
  ForgeConfig,
  ForgePackagerOptions,
} from "@electron-forge/shared-types";
import { FuseV1Options, FuseVersion } from "@electron/fuses";
import { MakerAppImage } from "@reforged/maker-appimage";
import child_process from "child_process";
import fs from "fs";
import path from "path";
import { mainConfig } from "./webpack.main.config";
import { rendererConfig } from "./webpack.renderer.config";

export default async function () {
  const signWindows = process.env.SP_WINDOWS_SIGN === "1";
  const windowsSigningHelper = path.join(__dirname, "sign-windows.py");
  const windowsSetupIcon = path.resolve(
    __dirname,
    "assets/images/streamplace-logo.ico",
  );
  // go get the version from the actual script
  const gitVersion = child_process
    .execSync("go run ../../pkg/config/git/git.go -v")
    .toString();
  let version = gitVersion.slice(1);

  let versionCode = child_process
    .execSync("go run ../../pkg/config/git/git.go --js")
    .toString();

  fs.writeFileSync("./src/version.ts", versionCode, "utf8");

  // https://github.com/Squirrel/Squirrel.Windows/issues/1394#issuecomment-2356692821
  // This makes the Desktop app have confusing numbers, but actual relases just use X.Y.Z
  // so it doesn't really matter. Those are just for testing.
  if (version.includes("-")) {
    version = version.replace("-", "-z");
  }

  const packagerConfig: ForgePackagerOptions = {
    asar: true,
    name: "Streamplace",
    appVersion: version,
    buildVersion: version,
    icon: "./assets/images/streamplace-logo",
    extraResource: ["./assets/images/streamplace-logo.png"],
  };

  const config: ForgeConfig = {
    packagerConfig: packagerConfig,
    hooks: {
      prePackage: async (config, plat, arch) => {
        let platform = plat;
        let architecture = arch;
        if (platform === "win32") {
          platform = "windows";
        }
        if (architecture === "x64") {
          architecture = "amd64";
        }
        let binary = `../../build-${platform}-${architecture}/streamplace`;
        if (platform === "windows") {
          binary += ".exe";
        }
        const exists = fs.existsSync(binary);
        if (!exists) {
          throw new Error(
            `could not find ${binary} while building electron bundle. do you need to run make ${platform}-${architecture}?`,
          );
        }

        if (!config.packagerConfig) {
          throw new Error("config.packageConfig undefined");
        }
        if (!config.packagerConfig.extraResource) {
          config.packagerConfig.extraResource = [];
        }
        // The OBS plugin from this same build, unpacked, for src/obs.ts to
        // install from.
        const target = `${platform}-${architecture}`;
        const pluginArchive = `../../bin/obs-streamplace-${gitVersion}-${target}.${platform === "windows" ? "zip" : "tar.gz"}`;
        if (!fs.existsSync(pluginArchive)) {
          throw new Error(
            `could not find ${pluginArchive} while building electron bundle. do you need to run make obs-plugin-${target}?`,
          );
        }
        const pluginDir = `./out/obs-plugin/${target}`;
        fs.rmSync(pluginDir, { recursive: true, force: true });
        fs.mkdirSync(pluginDir, { recursive: true });
        if (platform === "windows") {
          child_process.execFileSync("unzip", [
            "-q",
            pluginArchive,
            "-d",
            pluginDir,
          ]);
        } else {
          child_process.execFileSync("tar", [
            "-xzf",
            pluginArchive,
            "-C",
            pluginDir,
          ]);
        }
        const plugin = `${pluginDir}/obs-streamplace${platform === "darwin" ? ".plugin" : ""}`;

        config.packagerConfig.extraResource = [
          ...config.packagerConfig.extraResource,
          binary,
          plugin,
        ];
      },
      readPackageJson: async (forgeConfig, packageJson) => {
        packageJson.version = version;
        return packageJson;
      },
      postPackage: async (_config, packageResult) => {
        if (signWindows && packageResult.platform === "win32") {
          child_process.execFileSync(
            "python3",
            [windowsSigningHelper, "package", ...packageResult.outputPaths],
            { stdio: "inherit" },
          );
        }
        // macOS uses the built-in osxSign/osxNotarize above. Elsewhere (the
        // builder container) sign each .app with rcodesign so fuses, signing,
        // and notarization all still happen before the makers run.
        // STREAMPLACE_SKIP_SIGNING produces unsigned .app bundles for the
        // split build/sign workflow (make build-signable / make sign).
        if (
          process.platform === "darwin" ||
          process.env.STREAMPLACE_SKIP_SIGNING === "1"
        ) {
          return;
        }
        for (const outputPath of packageResult.outputPaths) {
          const app = fs
            .readdirSync(outputPath)
            .find((entry) => entry.endsWith(".app"));
          if (app) {
            child_process.execFileSync(
              path.join(__dirname, "../../hack/rcodesign-app.sh"),
              [path.join(outputPath, app)],
              { stdio: "inherit" },
            );
          }
        }
      },
      postMake: async (_config, makeResults) => {
        if (!signWindows) {
          return makeResults;
        }
        const vendor = path.join(
          path.dirname(
            require.resolve("electron-winstaller/package.json", {
              paths: [require.resolve("@electron-forge/maker-squirrel")],
            }),
          ),
          "vendor",
        );
        for (const result of makeResults) {
          if (result.platform !== "win32") {
            continue;
          }
          const fullPackage = result.artifacts.find((artifact) =>
            artifact.endsWith("-full.nupkg"),
          );
          const setup = result.artifacts.find((artifact) =>
            artifact.endsWith(".exe"),
          );
          if (!setup || !fullPackage) {
            throw new Error(
              "Squirrel output is missing Setup.exe or full.nupkg",
            );
          }
          // Squirrel-Mono skips signing its generated executables.
          child_process.execFileSync(
            "python3",
            [
              windowsSigningHelper,
              "squirrel",
              fullPackage,
              setup,
              vendor,
              windowsSetupIcon,
            ],
            { stdio: "inherit" },
          );
        }
        return makeResults;
      },
    },
    rebuildConfig: {},
    makers: [
      new MakerSquirrel({
        iconUrl:
          "https://git.stream.place/-/project/1/uploads/2e5899ffd2b4799ce661cf9b8675e610/streamplace-logo-256.ico",
        setupIcon: windowsSetupIcon,
        // Finalization changes the full package bytes. Never publish an
        // upstream delta computed from the unsigned package.
        ...(signWindows ? { noDelta: true } : {}),
      }),
      // @electron-forge/maker-dmg requires hdiutil, so non-macOS hosts build
      // the DMG from the signed bundle with hack/make-dmg.sh instead.
      ...(process.platform === "darwin"
        ? [
            new MakerDMG(
              {
                icon: "./assets/images/streamplace-logo.icns",
                appPath: "./Streamplace.app",
              },
              ["darwin"],
            ),
          ]
        : []),
      new MakerZIP({}, ["darwin"]),
      // The .deb installs chrome-sandbox setuid root, which AppImages can't do on
      // Ubuntu 24.04+ (unprivileged user namespaces are restricted there).
      new MakerDeb({
        options: {
          name: "streamplace-desktop",
          productName: "Streamplace",
          genericName: "Live Streaming",
          bin: "Streamplace",
          icon: "./assets/images/streamplace-logo.png",
          section: "video",
          categories: ["AudioVideo", "Video", "Network"],
          homepage: "https://stream.place",
        },
      }),
      new MakerAppImage({
        options: {
          bin: "Streamplace",
          icon: "./assets/images/streamplace-logo.png",
        },
      }),
    ],
    plugins: [
      new AutoUnpackNativesPlugin({}),
      new WebpackPlugin({
        mainConfig,
        packageSourceMaps: true,
        renderer: {
          config: rendererConfig,
          entryPoints: [
            {
              html: "./src/index.html",
              js: "./src/renderer.ts",
              name: "main_window",
              preload: {
                js: "./src/preload.ts",
              },
            },
          ],
        },
      }),
      // Fuses are used to enable/disable various Electron functionality
      // at package time, before code signing the application
      new FusesPlugin({
        version: FuseVersion.V1,
        [FuseV1Options.RunAsNode]: false,
        [FuseV1Options.EnableCookieEncryption]: true,
        [FuseV1Options.EnableNodeOptionsEnvironmentVariable]: false,
        [FuseV1Options.EnableNodeCliInspectArguments]: false,
        [FuseV1Options.EnableEmbeddedAsarIntegrityValidation]: false,
        [FuseV1Options.OnlyLoadAppFromAsar]: true,
      }),
    ],
    publishers: [
      new PublisherS3({
        endpoint: "http://192.168.8.136:9000",
        accessKeyId: "minioadmin",
        secretAccessKey: "minioadmin",
        public: true,
        bucket: "streamplace",
        region: "unused",
      }),
    ],
  };
  // Only the macOS host uses @electron/packager's built-in signing and
  // notarization. Elsewhere the postPackage hook signs with rcodesign; setting
  // osxNotarize here would make packager invoke Apple's notarytool on Linux.
  if (
    process.platform === "darwin" &&
    process.env.NOTARIZATION_TEAM_ID &&
    process.env.NOTARIZATION_EMAIL &&
    process.env.NOTARIZATION_PASSWORD
  ) {
    packagerConfig.osxNotarize = {
      teamId: process.env.NOTARIZATION_TEAM_ID,
      appleId: process.env.NOTARIZATION_EMAIL,
      appleIdPassword: process.env.NOTARIZATION_PASSWORD,
    };
    packagerConfig.osxSign = {
      optionsForFile: (filePath) => {
        // Here, we keep it simple and return a single entitlements.plist file.
        // You can use this callback to map different sets of entitlements
        // to specific files in your packaged app.
        return {
          entitlements: "./entitlements.plist",
        };
      },
    };
  }
  return config;
}
