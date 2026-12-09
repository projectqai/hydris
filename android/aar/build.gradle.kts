plugins {
    id("com.android.library")
    id("org.jetbrains.kotlin.android")
}

// Extract Go AAR at configuration time (it's already built by gomobile before Gradle runs)
val goAar = file("libs/hydris-go.aar")
val extractDir = file("${layout.buildDirectory.get()}/go-aar-extract")

if (goAar.exists()) {
    extractDir.deleteRecursively()
    extractDir.mkdirs()
    copy {
        from(zipTree(goAar))
        into(extractDir)
    }
}

// ONNX Runtime and the other libraries moxgo's runtime rules bundle for
// Android (see the Makefile's moxgo runtime bundle), from
// -PonnxruntimeJni=<dir> holding arm64-v8a/lib*.so. moxgo finds them in the
// app's native library directory.
val onnxDir = file("${layout.buildDirectory.get()}/onnxruntime-jni")
onnxDir.deleteRecursively()
val onnxJni = findProperty("onnxruntimeJni") as String?
if (onnxJni != null) {
    copy {
        from(file(onnxJni)) { include("**/*.so") }
        into(onnxDir)
    }
} else {
    logger.warn("onnxruntimeJni not set: the AAR has no ONNX Runtime, embedded moxgo will not run (make android sets it)")
}

android {
    namespace = "ai.projectq.hydris"
    compileSdk = 34

    defaultConfig {
        minSdk = 24
        consumerProguardFiles("proguard-rules.pro")
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_11
        targetCompatibility = JavaVersion.VERSION_11
    }

    kotlinOptions {
        jvmTarget = "11"
    }

    sourceSets["main"].jniLibs.srcDir("${extractDir}/jni")
    sourceSets["main"].jniLibs.srcDir(onnxDir)
}

dependencies {
    api(files("${extractDir}/classes.jar"))
    api(project(":hal"))
    implementation("androidx.core:core-ktx:1.12.0")
}
