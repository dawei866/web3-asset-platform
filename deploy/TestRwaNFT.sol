// SPDX-License-Identifier: MIT
pragma solidity ^0.8.20;

// Sepolia RWA certificate test contract (minimal self-contained ERC721, no third-party dependencies, compiles and deploys directly in Remix)
// ABI aligned with the middleware platform's eth.go conventions: mint(address,uint256) / burn(uint256) / ownerOf / totalSupply
// The Transfer event carries tokenId as indexed (standard ERC721 style; the platform indexer already parses it)
contract TestRwaNFT {
    string public name = "Test RWA Certificate";
    string public symbol = "TRWA";
    address public immutable owner;

    uint256 public totalSupply;
    mapping(uint256 => address) private _owners;
    mapping(address => uint256) public balanceOf;

    event Transfer(address indexed from, address indexed to, uint256 indexed tokenId);

    modifier onlyOwner() {
        require(msg.sender == owner, "not owner");
        _;
    }

    constructor() {
        owner = msg.sender;
    }

    // Mint a certificate (only the contract owner = platform operator can broadcast the call)
    function mint(address to, uint256 tokenId) external onlyOwner {
        require(_owners[tokenId] == address(0), "already minted");
        _owners[tokenId] = to;
        balanceOf[to] += 1;
        totalSupply += 1;
        emit Transfer(address(0), to, tokenId);
    }

    // Burn a certificate: callable by the token holder or the contract owner
    function burn(uint256 tokenId) external {
        address holder = _owners[tokenId];
        require(holder != address(0), "not exist");
        require(msg.sender == holder || msg.sender == owner, "not authorized");
        _owners[tokenId] = address(0);
        balanceOf[holder] -= 1;
        totalSupply -= 1;
        emit Transfer(holder, address(0), tokenId);
    }

    function ownerOf(uint256 tokenId) external view returns (address) {
        require(_owners[tokenId] != address(0), "not exist");
        return _owners[tokenId];
    }

    function _transfer(address from, address to, uint256 tokenId) internal {
        require(_owners[tokenId] == from, "not owner");
        _owners[tokenId] = to;
        balanceOf[from] -= 1;
        balanceOf[to] += 1;
        emit Transfer(from, to, tokenId);
    }

    // Standard ERC721 transfer interface (compliance checks live in the platform business layer)
    function transferFrom(address from, address to, uint256 tokenId) external {
        require(msg.sender == _owners[tokenId], "not owner");
        _transfer(from, to, tokenId);
    }
}
