# Reproducible terminal demo for README.md (run: vhs assets/demo.tape).
# Uses assets/demo-shim.sh to replay the Daytona chase loader and measured
# output formats with no API calls.

Output assets/demo.gif

Set Shell "bash"
Set FontFamily "Hack"
Set FontSize 24
Set LineHeight 1.15
Set Width 1480
Set Height 580
Set Padding 32
Set WindowBar Colorful
Set BorderRadius 10
Set Theme "Catppuccin Mocha"
Set Framerate 24
Set TypingSpeed 35ms

Hide
Type "set +m" Enter
Type "export TZ=UTC" Enter
Type "source assets/demo-shim.sh" Enter
Type "export PS1='\[\e[38;5;114m\]\$\[\e[0m\] '" Enter
Type "clear" Enter
Sleep 300ms
Show

Sleep 400ms
Type "rbox new work" Enter
Sleep 4.4s

Type "uname -s" Enter
Sleep 900ms

Type "exit" Enter
Sleep 500ms

Type "rbox pause work" Enter
Sleep 1.0s

Type "rbox ls" Enter
Sleep 1.4s

Type "# Next week: click work.rbox in Rex, or just:" Enter
Sleep 450ms

Type "rbox work" Enter
Sleep 3.0s
