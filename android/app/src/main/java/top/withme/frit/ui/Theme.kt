package top.withme.frit.ui

import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color

// ChatGPT 风格中性黑白灰 + 祖母绿点缀
val FritEmerald = Color(0xFF10A37F)
val FritDanger = Color(0xFFDC2626)
val FritDangerDark = Color(0xFFF87171)
val FritAmber = Color(0xFFD97706)
val FritAmberDark = Color(0xFFFBBF24)

private val LightColors = lightColorScheme(
    primary = Color(0xFF0D0D0D),
    onPrimary = Color(0xFFFFFFFF),
    secondary = FritEmerald,
    onSecondary = Color(0xFFFFFFFF),
    background = Color(0xFFFFFFFF),
    onBackground = Color(0xFF0D0D0D),
    surface = Color(0xFFFFFFFF),
    onSurface = Color(0xFF0D0D0D),
    surfaceVariant = Color(0xFFF9F9F9),
    onSurfaceVariant = Color(0xFF5D5D5D),
    outline = Color(0xFFE5E5E5),
    outlineVariant = Color(0xFFD4D4D4),
    error = FritDanger,
    onError = Color(0xFFFFFFFF),
)

private val DarkColors = darkColorScheme(
    primary = Color(0xFFFFFFFF),
    onPrimary = Color(0xFF0D0D0D),
    secondary = FritEmerald,
    onSecondary = Color(0xFFFFFFFF),
    background = Color(0xFF212121),
    onBackground = Color(0xFFECECEC),
    surface = Color(0xFF262626),
    onSurface = Color(0xFFECECEC),
    surfaceVariant = Color(0xFF171717),
    onSurfaceVariant = Color(0xFFB4B4B4),
    outline = Color(0xFF383838),
    outlineVariant = Color(0xFF4A4A4A),
    error = FritDangerDark,
    onError = Color(0xFF0D0D0D),
)

@Composable
fun FritTheme(
    darkTheme: Boolean,
    content: @Composable () -> Unit,
) {
    MaterialTheme(
        colorScheme = if (darkTheme) DarkColors else LightColors,
        content = content,
    )
}
