package expo.modules.clipview

import android.content.Context
import expo.modules.kotlin.AppContext
import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition
import expo.modules.kotlin.views.ExpoView

class ClipViewModule : Module() {
  override fun definition() = ModuleDefinition {
    Name("ClipView")
    View(ClipView::class) {}
  }
}

// React Native turns child clipping off on its views, so Android counts a change in any of them
// as damage to the whole window. With clipping on here, a change inside repaints only this area.
class ClipView(context: Context, appContext: AppContext) : ExpoView(context, appContext) {
  init {
    clipChildren = true
  }
}
