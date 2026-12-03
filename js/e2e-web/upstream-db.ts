import { execFileSync } from "node:child_process";

// Read-only view of one upstream-topology node's databases, for assertions
// about what the node itself indexed or stored.
export function query<T>(
  node: "local" | "station",
  database: "index" | "state",
  sql: string,
  params: unknown[] = [],
): T[] {
  const dir =
    process.env[
      node === "local" ? "E2E_LOCAL_DATA_DIR" : "E2E_STATION_DATA_DIR"
    ]!;
  return JSON.parse(
    execFileSync(
      "python3",
      [
        "-c",
        `
import glob, json, sqlite3, sys
root, kind, sql, params = sys.argv[1:]
paths = glob.glob(root + '/index/index_*.sqlite') if kind == 'index' else [root + '/state.sqlite']
if len(paths) != 1:
    raise RuntimeError('expected exactly one harness database: ' + repr(paths))
conn = sqlite3.connect('file:' + paths[0] + '?mode=ro', uri=True, timeout=10)
conn.row_factory = sqlite3.Row
print(json.dumps([dict(row) for row in conn.execute(sql, json.loads(params))]))
`,
        dir,
        database,
        sql,
        JSON.stringify(params),
      ],
      { encoding: "utf8" },
    ),
  );
}
