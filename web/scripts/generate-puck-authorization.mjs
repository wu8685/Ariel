import { readFile, writeFile } from "node:fs/promises";
import { compile } from "json-schema-to-typescript";

const protocol = JSON.parse(await readFile(new URL("../../protocol/v1.schema.json", import.meta.url), "utf8"));
const definitions = Object.fromEntries(["id", "puckAuthorizationRule", "puckAuthorizationCard"].map(name => [name, protocol.$defs[name]]));
const schema = {
  title: "Puck authorization data",
  anyOf: [
    { $ref: "#/$defs/puckAuthorizationRule" },
    { $ref: "#/$defs/puckAuthorizationCard" },
  ],
  $defs: definitions,
};
await writeFile(new URL("../src/generated/puck-authorization.d.ts", import.meta.url), await compile(schema, "PuckAuthorizationData"));
