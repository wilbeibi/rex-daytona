# Reproducible terminal demo for README.md (run: vhs assets/demo.tape).
# Uses assets/demo-shim.sh to replay the Daytona chase loader and measured
# output formats with no API calls.

Output assets/demo.gif

Set Shell "bash"
Set FontFamily "Hack"
Set FontSize 24
Set LineHeight 1.15
Set Width 1320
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
Type "rex-daytona up work" Enter
Sleep 4.5s

Type "rex-daytona pause work" Enter
Sleep 1.0s

Type "rex-daytona ls" Enter
Sleep 1.3s

Type "# Next week: click daytona-work in Rex (or ssh)" Enter
Sleep 450ms

Type "ssh daytona-work uname -s" Enter
Sleep 2.6s
