!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "FileFunc.nsh"

!ifndef VERSION
  !define VERSION "v1.3.0"
!endif
!ifndef NUMVER
  !define NUMVER "1.3.0.0"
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
Unicode true

; Windows File Properties -> Details metadata on Setup EXE
VIProductVersion "${NUMVER}"
VIAddVersionKey "ProductName" "QuickDrop LAN Setup"
VIAddVersionKey "CompanyName" "QuickDrop LAN"
VIAddVersionKey "FileDescription" "QuickDrop LAN ${VERSION} Windows Installer"
VIAddVersionKey "FileVersion" "${NUMVER}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "Copyright (c) QuickDrop LAN"

; Branded MUI2 Visuals
!define MUI_ICON "assets\quickdrop.ico"
!define MUI_UNICON "assets\quickdrop.ico"
!define MUI_WELCOMEFINISHPAGE_BITMAP "assets\installer_sidebar.bmp"
!define MUI_UNWELCOMEFINISHPAGE_BITMAP "assets\installer_sidebar.bmp"
!define MUI_HEADERIMAGE
!define MUI_HEADERIMAGE_RIGHT
!define MUI_HEADERIMAGE_BITMAP "assets\installer_header.bmp"
!define MUI_HEADERIMAGE_UNBITMAP "assets\installer_header.bmp"
!define MUI_ABORTWARNING

Var PrevVersion
Var WelcomeText

!define MUI_WELCOMEPAGE_TITLE "QuickDrop LAN ${VERSION}"
!define MUI_WELCOMEPAGE_TEXT "$WelcomeText"

!define MUI_FINISHPAGE_TITLE "QuickDrop LAN ${VERSION} is Ready"
!define MUI_FINISHPAGE_TEXT "QuickDrop LAN has been installed on your PC.$\r$\n$\r$\nYour paired devices and settings are preserved across upgrades."
!define MUI_FINISHPAGE_RUN
!define MUI_FINISHPAGE_RUN_TEXT "Launch QuickDrop LAN now"
!define MUI_FINISHPAGE_RUN_FUNCTION LaunchQuickDrop

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_WELCOME
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_UNPAGE_FINISH

!insertmacro MUI_LANGUAGE "English"

Function LaunchQuickDrop
  ExecShell "" "$INSTDIR\QuickDrop.exe"
FunctionEnd

Function .onInit
  ReadRegStr $PrevVersion HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "DisplayVersion"
  ${If} $PrevVersion != ""
    StrCpy $WelcomeText "Smart Upgrade Detected: QuickDrop LAN $PrevVersion is currently installed.$\r$\n$\r$\nThis wizard will cleanly upgrade you to ${VERSION} while keeping all your paired devices and settings intact."
  ${Else}
    StrCpy $WelcomeText "Welcome to the QuickDrop LAN ${VERSION} Setup Wizard.$\r$\n$\r$\nTransfer files, folders, media, and clipboard between your phone and PC at full local Wi-Fi / LAN speed — no internet required."
  ${EndIf}
FunctionEnd

Section "QuickDrop LAN (Core App)" SecCore
  SectionIn RO
  SetOutPath "$INSTDIR"

  ; Close any running QuickDrop instance cleanly before installing/upgrading
  nsExec::ExecToLog 'taskkill /F /IM QuickDrop.exe'
  Sleep 500

  File "/oname=QuickDrop.exe" "${EXE_PATH}"
  File "assets\quickdrop.ico"

  WriteUninstaller "$INSTDIR\Uninstall.exe"

  ; Start Menu Shortcuts
  CreateDirectory "$SMPROGRAMS\QuickDrop LAN"
  CreateShortcut "$SMPROGRAMS\QuickDrop LAN\QuickDrop LAN.lnk" "$INSTDIR\QuickDrop.exe" "" "$INSTDIR\quickdrop.ico"
  CreateShortcut "$SMPROGRAMS\QuickDrop LAN\Uninstall QuickDrop LAN.lnk" "$INSTDIR\Uninstall.exe"

  ; Remember InstallDir for future smart upgrades
  WriteRegStr HKCU "Software\QuickDropLAN" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "Software\QuickDropLAN" "Version" "${VERSION}"

  ; Compute Installed Size (KB) for Windows Installed Apps
  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  IntFmt $0 "0x%08X" $0

  ; Add/Remove Programs Metadata
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "DisplayName" "QuickDrop LAN"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "Publisher" "QuickDrop LAN"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "DisplayIcon" "$INSTDIR\QuickDrop.exe"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "EstimatedSize" "$0"
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "NoModify" 1
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuickDropLAN" "NoRepair" 1
SectionEnd

Section "Desktop Shortcut" SecDesktop
  CreateShortcut "$DESKTOP\QuickDrop LAN.lnk" "$INSTDIR\QuickDrop.exe" "" "$INSTDIR\quickdrop.ico"
SectionEnd

Section "Start with Windows (Silent Tray)" SecStartup
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "QuickDropLAN" '"$INSTDIR\QuickDrop.exe"'
SectionEnd

Section 'Right-Click "Send via QuickDrop"' SecContext
  WriteRegStr HKCU "Software\Classes\*\shell\QuickDropSend" "" "Send via QuickDrop"
  WriteRegStr HKCU "Software\Classes\*\shell\QuickDropSend" "Icon" "$INSTDIR\QuickDrop.exe"
  WriteRegStr HKCU "Software\Classes\*\shell\QuickDropSend" "MultiSelectModel" "Player"
  WriteRegStr HKCU "Software\Classes\*\shell\QuickDropSend\command" "" '"$INSTDIR\QuickDrop.exe" --send "%1"'
  WriteRegStr HKCU "Software\Classes\Directory\shell\QuickDropSend" "" "Send via QuickDrop"
  WriteRegStr HKCU "Software\Classes\Directory\shell\QuickDropSend" "Icon" "$INSTDIR\QuickDrop.exe"
  WriteRegStr HKCU "Software\Classes\Directory\shell\QuickDropSend" "MultiSelectModel" "Player"
  WriteRegStr HKCU "Software\Classes\Directory\shell\QuickDropSend\command" "" '"$INSTDIR\QuickDrop.exe" --send "%1"'
SectionEnd

!insertmacro MUI_FUNCTION_DESCRIPTION_BEGIN
  !insertmacro MUI_DESCRIPTION_TEXT ${SecCore} "Core QuickDrop LAN native Windows 11 app and background transfer engine."
  !insertmacro MUI_DESCRIPTION_TEXT ${SecDesktop} "Adds a QuickDrop LAN icon to your Windows Desktop."
  !insertmacro MUI_DESCRIPTION_TEXT ${SecStartup} "Automatically starts QuickDrop LAN silently in the system tray at login."
  !insertmacro MUI_DESCRIPTION_TEXT ${SecContext} "Adds 'Send via QuickDrop' to Windows Explorer right-click menus for files and folders."
!insertmacro MUI_FUNCTION_DESCRIPTION_END

Section "Uninstall"
  nsExec::ExecToLog 'taskkill /F /IM QuickDrop.exe'
  Sleep 500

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
