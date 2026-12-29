# NFS kernel mTLS (xprtsec=mtls, RFC 9289).
#
# Certificates are issued by cert-manager (internal-ca ClusterIssuer) and synced
# to the host by the nfs-mtls-cert-sync DaemonSet in the cert-system namespace.
# tlshd reads cert/key/ca from /var/lib/nfs-mtls/ at handshake time — cert rotation
# is picked up automatically on the next NFS connection without restarting anything.
#
# tlshd runs as a static system user (not DynamicUser) so that the nfs-mtls-cert-sync
# DaemonSet can reliably chown the private key to tlshd regardless of boot order.
#
# See docs/nfs-mtls.md for architecture details, PVC examples, and troubleshooting.
{
  config,
  lib,
  pkgs,
  ...
}: let
  cfg = config.services.nfs-mtls;
  certDir = "/var/lib/nfs-mtls";
in {
  options.services.nfs-mtls = {
    enable = lib.mkEnableOption "NFS kernel mTLS via tlshd";

    serverMode = lib.mkEnableOption "server-mode: export /storage/nas/k8s with xprtsec=mtls and configure tlshd as NFS server";

    clientMode = lib.mkEnableOption "client-mode: configure tlshd so kernel NFS mounts can use xprtsec=mtls";
  };

  config = lib.mkIf cfg.enable {
    # kTLS kernel module required for NFS-over-TLS
    boot.kernelModules = ["tls"];

    # Static system user for tlshd so the nfs-mtls-cert-sync DaemonSet can chown
    # the private key to a predictable user regardless of service start order.
    users.users.tlshd = {
      isSystemUser = true;
      group = "tlshd";
      description = "tlshd NFS kernel TLS handshake daemon";
    };
    users.groups.tlshd = {};

    # Cache the mtls certificate dir
    environment.persistence."/cache".directories = [
      "/var/lib/nfs-mtls"
    ];

    # NFSv4-only: disable v2/v3 while still allowing the default nfs-server unit
    # dependencies (rpcbind/mountd) to start so nfs-server can come up cleanly.
    services.nfs.server.enable = true;
    services.nfs.settings.nfsd = {
      vers2 = "n";
      vers3 = "n";
      vers4 = "y";
      "vers4.1" = "y";
      "vers4.2" = "y";
    };

    networking.firewall.allowedTCPPorts = [2049];

    # tlshd: userspace TLS handshake daemon invoked by the kernel for NFS-over-TLS connections.
    # Certs are written to certDir by the nfs-mtls-cert-sync DaemonSet and read at handshake time.
    # DynamicUser is disabled in favour of the static tlshd user defined above.
    system.services.tlshd = {
      imports = [pkgs.ktls-utils.services.default];
      tlshd.settings =
        lib.optionalAttrs cfg.serverMode {
          "authenticate.server" = {
            "x509.certificate" = "${certDir}/cert.pem";
            "x509.private_key" = "${certDir}/key.pem";
            "x509.truststore" = "${certDir}/ca.crt";
          };
        }
        // lib.optionalAttrs cfg.clientMode {
          "authenticate.client" = {
            "x509.certificate" = "${certDir}/cert.pem";
            "x509.private_key" = "${certDir}/key.pem";
            "x509.truststore" = "${certDir}/ca.crt";
          };
        };
    };

    # Override DynamicUser so the static tlshd user above is used instead.
    systemd.services.tlshd.serviceConfig = {
      DynamicUser = lib.mkForce false;
      User = "tlshd";
      Group = "tlshd";
    };

    # Export /storage/nas with xprtsec=mtls enforced, node LAN only.
    # Pod CIDR is intentionally excluded from the root export: kernel NFS mounts go
    # through the CSI node plugin (node IP), so broad pod-level access is neither
    # needed nor permitted.
    services.nfs.server.exports = lib.mkIf cfg.serverMode ''
      /storage/nas 10.69.80.0/25(rw,async,fsid=0,insecure,no_subtree_check,no_root_squash,pnfs,xprtsec=mtls)
    '';

    # Pre-create the root directory used by the CSI driver for per-PV subdirectories,
    # plus one named data dir per app that mounts a static NFS PV, owned by that
    # app's numeric UID/GID. NFSv4 authorises by numeric ID and these pods run as
    # non-root, so the backing dir must already be owned by the pod's UID for it
    # to read/write. In both cases only bulk data lives on NFS; the SQLite state
    # (syncthing's DB, copyparty's index/thumbnail cache) is on Longhorn instead.
    #
    #   syncthing       8384:8384   synced folder trees. Syncthing creates each
    #                               folder 0700; OrcaSlicer Presets is 0755 so
    #                               bambuddy's slicer (2002) can read it
    #   copyparty       3923:3923   the private root volume
    #   victoriametrics 65534:65534 vmbackup destination
    #   arr-stack       1200:1200   prowlarr/radarr/sonarr app backups, one
    #                               subdir per app (mounted via subPath, which
    #                               kubelet would otherwise create root-owned)
    #   jellyfin        1200:1200   jellyfin server backups
    #   spoolman        1000:1000   spoolman database backups
    #   wake-word-      2400:2400   device clips (0750: room audio) and training
    #   trainer                     runs (0755: the publisher, as copyparty's
    #                               3923, reads the model it promotes)
    systemd.tmpfiles.rules = lib.mkIf cfg.serverMode ([
        "d /storage/nas/k8s 0755 root root -"
        "d /storage/nas/backups/syncthing 0755 8384 8384 -"
        "d /storage/nas/backups/syncthing/data 0755 8384 8384 -"
        "d \"/storage/nas/backups/syncthing/data/OrcaSlicer Presets\" 0755 8384 8384 -"
        "d /storage/nas/backups/copyparty 0755 3923 3923 -"
        "d /storage/nas/backups/copyparty/data 0755 3923 3923 -"
        "d /storage/nas/backups/victoriametrics 0750 65534 65534 -"
        "d /storage/nas/backups/arr-stack 0750 1200 1200 -"
        "d /storage/nas/backups/jellyfin 0750 1200 1200 -"
        "d /storage/nas/backups/spoolman 0750 1000 1000 -"
        "d /storage/nas/backups/wake-word-trainer 0755 2400 2400 -"
        "d /storage/nas/backups/wake-word-trainer/clips 0750 2400 2400 -"
        "d /storage/nas/backups/wake-word-trainer/runs 0755 2400 2400 -"
      ]
      ++ map (app: "d /storage/nas/backups/arr-stack/${app} 0750 1200 1200 -") [
        "prowlarr"
        "radarr"
        "sonarr"
      ]);
  };
}
