{ pkgs, ... }:

{
  overlays = [
    (final: prev: {
      godocsync = prev.buildGoLatestModule {
        pname = "godocsync";
        version = "0-unstable-2026-10-18";
        src = prev.fetchFromGitHub {
          owner = "sollniss";
          repo = "godocsync";
          rev = "0a0229fb6bf6e60250f91bf46366ffd6805b7c30";
          hash = "sha256-rWCPg/iPUASCTqdXs+wyYPtgss6DkBbfNn5ncSJQ3lA=";
        };
        vendorHash = "sha256-lq4XTYCEMESrgBm5R7x0fp7ydN6YLMmurOLc4jEoS9Y=";
        subPackages = [ "cmd/godocsync" ];
        doCheck = false;
      };

      mdsync = prev.buildGoLatestModule {
        pname = "mdsync";
        version = "0-unstable-2026-05-26";
        src = prev.fetchFromGitHub {
          owner = "sollniss";
          repo = "mdsync";
          rev = "686c97e6ac941e23f146ebbc067a8bbb8914c588";
          hash = "sha256-ykb3GCNU3UtABLvB0CZLhrZ0cS+Rypy0X/wkuTsPiEE=";
        };
        vendorHash = null; # no external dependencies
        subPackages = [ "cmd/mdsync" ];
      };
    })
  ];

  languages.go = {
    enable = true;
    package = pkgs.go_latest;
  };

  packages = with pkgs; [
    go-task
    golangci-lint
    godocsync
    mdsync
  ];

  enterShell = ''
    go version
    task --list
  '';

  # Defer to the Taskfile so "what testing means" is defined in one place.
  enterTest = ''
    task test
  '';
}
