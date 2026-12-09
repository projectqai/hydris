const { withMainActivity, AndroidConfig } = require("expo/config-plugins");

const IMPORTS = [
  "ai.projectq.hydris.HydrisManager",
  "expo.modules.hydrisengine.HydrisEngineModule",
];

const METHOD = `
  override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, grantResults: IntArray) {
    super.onRequestPermissionsResult(requestCode, permissions, grantResults)
    HydrisManager.onPermissionsResult(requestCode)
    HydrisEngineModule.onPermissionsResult(requestCode)
  }`;

const BACK_TO_BACKGROUND = `
  override fun invokeDefaultOnBackPressed() {
    moveTaskToBack(true)
  }
`;

const TEMPLATE_BACK_METHOD =
  /(\n {2}\/\*\*(?:(?!\*\/)[\s\S])*\*\/)?\n {2}override fun invokeDefaultOnBackPressed\(\) \{[\s\S]*?\n {2}\}\n/;

const withHydrisEngine = (config) => {
  return withMainActivity(config, (config) => {
    let contents = config.modResults.contents;

    contents = AndroidConfig.CodeMod.addImports(contents, IMPORTS, false);

    if (!TEMPLATE_BACK_METHOD.test(contents)) {
      throw new Error(
        "withHydrisEngine: MainActivity has no invokeDefaultOnBackPressed to replace",
      );
    }

    contents = contents.replace(TEMPLATE_BACK_METHOD, BACK_TO_BACKGROUND);

    if (!contents.includes("onRequestPermissionsResult")) {
      contents = AndroidConfig.CodeMod.appendContentsInsideDeclarationBlock(
        contents,
        "class MainActivity",
        METHOD,
      );
    }

    config.modResults.contents = contents;
    return config;
  });
};

module.exports = withHydrisEngine;
