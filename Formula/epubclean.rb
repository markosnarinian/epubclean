class Epubclean < Formula
  desc "Check EPUB books for risky content and rebuild them from safe parts"
  homepage "https://github.com/markosnarinian/epubclean"
  url "https://github.com/markosnarinian/epubclean/archive/refs/tags/v0.1.2.tar.gz"
  sha256 "b0cda82fddbdcc4b5f931ec1908ac4a046c949abf68a113abdd0d860d9aea555"
  license "MIT"
  head "https://github.com/markosnarinian/epubclean.git", branch: "main"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w -X main.version=#{version}")
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/epubclean --version")
    (testpath/"notabook.epub").write "%PDF-1.4 not a book"
    output = shell_output("#{bin}/epubclean --dry-run #{testpath}/notabook.epub 2>&1", 3)
    assert_match "is not an EPUB", output
  end
end
