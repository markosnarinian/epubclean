class Epubclean < Formula
  desc "Check EPUB books for risky content and rebuild them from safe parts"
  homepage "https://github.com/markosnarinian/epubclean"
  url "https://github.com/markosnarinian/epubclean/archive/refs/tags/v0.1.0.tar.gz"
  sha256 "1b230688f0ac7c91b9c9d59ff3c6b20677f7394cbd0a6c7046bb4b63d332e65e"
  license "MIT"
  head "https://github.com/markosnarinian/epubclean.git", branch: "main"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w -X main.version=#{version}")
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/epubclean --version")
    (testpath/"notabook.epub").write "%PDF-1.4 not a book"
    output = shell_output("#{bin}/epubclean --dry-run #{testpath}/notabook.epub", 2)
    assert_match "not a book", output
  end
end
