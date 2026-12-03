export default function getEnv() {
  let updateBaseUrl = "https://stream.place";
  if (process.env["AQD_UPDATE_BASE_URL"]) {
    updateBaseUrl = process.env["AQD_UPDATE_BASE_URL"];
  }
  const isDev = process.env["WEBPACK_SERVE"] === "true";
  if (!isDev) {
    return {
      isDev: false,
      skipNode: false,
      updateBaseUrl,
    };
  }
  return {
    isDev: true,
    skipNode: process.env["AQD_SKIP_NODE"] !== "false",
    noUpdate: process.env["AQD_NO_UPDATE"] === "true",
    updateBaseUrl,
  };
}
