!include "MUI2.nsh"

!ifndef VERSION
  !define VERSION "v1.2.7"
!endif
!ifndef EXE_PATH
  !define EXE_PATH "QuickDrop-PC.exe"
!endif
!ifndef OUT_SETUP
  !define OUT_SETUP "QuickDrop-PC-Setup.exe"
!endif

Name "QuickDrop LAN ${VERSION}"
OutFile "${OUT_SETUP}"
InstallDir "$LOCALAPPDATA\Programs\QuickDrop LAN"
InstallDirRegKey HKCU "Software\QuickDropLAN" "InstallDir"
RequestExecutionLevel user
SetCompressor /SOLID lzma

!define MUI_ICON "assets\quickdrop.ico"
!define MUI_UNICON "assets\quickdrop.ico"
!define MUI_ABORTWARNING
!define MUI_FINISHPAGE_RUN "$INSTDIR\QuickDrop.exe"
!define MUI_FINISHPAGE_RUN_TEXT "Launch QuickDrop LAN in System Tray"

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"

Section "QuickDrop LAN" SecMain
  SetOutPath "$INSTDIR"

  ; Close any running instance cleanly before upgrading
  nsExec::ExecToLog 'taskkill /F /IM QuickDrop.exe'
  Sleep 400

  File "/oname=QuickDrop.exe" "${EXE_PATH}"
  File "assets\quickdrop.ico"

  WriteUninstaller "$INSTDIR\Uninstall.exe"

  ; Start Menu & Desktop Shortcuts
  CreateDirectory "$SMPROGRAMS\QuickDrop LAN"
  CreateShortcut "$SMPROGRAMS\QuickDrop LAN\QuickDrop LAN.lnk" "$INSTDIR\QuickDrop.exe" "" "$INSTDIR\quickdrop.ico"
  CreateShortcut "$SMPROGRAMS\QuickDrop LAN\Uninstall QuickDrop LAN.lnk" "$INSTDIR\Uninstall.exe"
  CreateShortcut "$DESKTOP\QuickDrop LAN.lnk" "$INSTDIR\QuickDrop.exe" "" "$INSTDIR\quickdrop.ico"

  ; Windows Startup & Explorer Right-Click Send via QuickDrop
  WriteRegStr HKCU "Software\QuickDropLAN" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "QuickDropLAN" '"$INSTDIR\QuickDrop.exe"'
  WriteRegStr HKCU "Software\Classes\*\shell\QuickDropSend" "" "Send via QuickDrop"
  WriteRegStr HKCU "Software\Classes\*\shell\QuickDropSend" "Icon" "$INSTDIR\QuickDrop.exe"
  WriteRegStr HKCU "Software\Classes\*\shell\QuickDropSend\command" "" '"$INSTDIR\QuickDrop.exe" --send "%1"'
  WriteRegStr HKCU "Software\Classes\Directory\shell\QuickDropSend" "" "Send via QuickDrop"
  WriteRegStr HKCU "Software\Classes\Directory\shell\QuickDropSend" "Icon" "$INSTDIR\QuickDrop.exe"
  WriteRegStr HKCU "Software\Classes\Directory\shell\QuickDropSend\command" "" '"$INSTDIR\QuickDrop.exe" --send "%1"'

  ; Add/Remove Programs Entry
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "DisplayName" "QuickDrop LAN"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "Publisher" "QuickDrop LAN"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "DisplayIcon" "$INSTDIR\QuickDrop.exe"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "UninstallString" '"$INSTDIR\Uninstall.exe"'
SectionEnd

Section "Uninstall"
  nsExec::ExecToLog 'taskkill /F /IM QuickDrop.exe'
  Sleep 400

  Delete "$INSTDIR\QuickDrop.exe"
  Delete "$INSTDIR\quickdrop.ico"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"

  Delete "$DESKTOP\QuickDrop LAN.lnk"
  Delete "$SMPROGRAMS\QuickDrop LAN\QuickDrop LAN.lnk"
  Delete "$SMPROGRAMS\QuickDrop LAN\Uninstall QuickDrop LAN.lnk"
  RMDir "$SMPROGRAMS\QuickDrop LAN"

  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "QuickDropLAN"
  DeleteRegKey HKCU "Software\Classes\*\shell\QuickDropSend"
  DeleteRegKey HKCU "Software\Classes\Directory\shell\QuickDropSend"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN"
  DeleteRegKey HKCU "Software\QuickDropLAN"
SectionEnd
