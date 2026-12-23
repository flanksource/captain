export function browserDefines(command: "serve" | "build") {
  return {
    "process.env.NODE_ENV": JSON.stringify(
      command === "serve" ? "development" : "production",
    ),
  };
}
